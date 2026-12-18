package service

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// setL2TPHookTestPaths redirects the hook + spool paths at a temp dir so
// the installer tests never touch the real /etc/ppp or /var/lib/x-ui.
func setL2TPHookTestPaths(t *testing.T, root string) (upPath, downPath, spoolBase string) {
	t.Helper()
	upPath = filepath.Join(root, "ppp", "ip-up.d", "99-nova-l2tp")
	downPath = filepath.Join(root, "ppp", "ip-down.d", "99-nova-l2tp")
	spoolBase = filepath.Join(root, "spool")
	l2tpIPUpHookPathOverride = upPath
	l2tpIPDownHookPathOverride = downPath
	l2tpSpoolBaseOverride = spoolBase
	t.Cleanup(func() {
		l2tpIPUpHookPathOverride = ""
		l2tpIPDownHookPathOverride = ""
		l2tpSpoolBaseOverride = ""
	})
	return upPath, downPath, spoolBase
}

// TestEnsureL2TPAccountingHooks is the defect #1 repro: on the Turkey
// host the pppd hooks were absent entirely (only the distro
// 0000usepeerdns in ip-up.d/ip-down.d, no spool dir), because
// writeHookScripts ran only inside AutoInstallL2TP. The installer must
// create both hooks + the spool dirs from scratch, be a no-op on a
// second run, and repair a corrupted hook or a cleared executable bit.
func TestEnsureL2TPAccountingHooks(t *testing.T) {
	root := t.TempDir()
	upPath, downPath, spoolBase := setL2TPHookTestPaths(t, root)
	svc := NewL2TPService()

	if err := svc.EnsureL2TPAccountingHooks(); err != nil {
		t.Fatalf("EnsureL2TPAccountingHooks: %v", err)
	}
	for _, dir := range []string{l2tpSessionsDir(), l2tpFinalDir()} {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			t.Fatalf("spool dir %s missing: %v", dir, err)
		}
	}
	if spoolBase != getL2TPSpoolBase() {
		t.Fatalf("spool base = %q, want %q", getL2TPSpoolBase(), spoolBase)
	}
	for _, tc := range []struct {
		path string
		want string
	}{
		{upPath, renderL2TPIPUpHook()},
		{downPath, renderL2TPIPDownHook()},
	} {
		data, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s: %v", tc.path, err)
		}
		if string(data) != tc.want {
			t.Fatalf("hook %s content mismatch:\n got: %q\nwant: %q", tc.path, string(data), tc.want)
		}
		if st, err := os.Stat(tc.path); err != nil || st.Mode().Perm()&0o111 == 0 {
			t.Fatalf("hook %s must be executable, mode %v err %v", tc.path, st.Mode(), err)
		}
	}

	// Second run: idempotent — nothing rewritten (mtimes unchanged).
	mtime := func(p string) time.Time {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return st.ModTime()
	}
	upMtime, downMtime := mtime(upPath), mtime(downPath)
	time.Sleep(10 * time.Millisecond)
	if err := svc.EnsureL2TPAccountingHooks(); err != nil {
		t.Fatalf("second EnsureL2TPAccountingHooks: %v", err)
	}
	if !mtime(upPath).Equal(upMtime) || !mtime(downPath).Equal(downMtime) {
		t.Fatal("second run must not rewrite hooks whose content already matches")
	}

	// Corrupted hook content is repaired.
	if err := os.WriteFile(downPath, []byte("#!/bin/sh\necho broken\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureL2TPAccountingHooks(); err != nil {
		t.Fatalf("Ensure after corruption: %v", err)
	}
	if data, _ := os.ReadFile(downPath); string(data) != renderL2TPIPDownHook() {
		t.Fatalf("corrupted down hook was not repaired, got %q", string(data))
	}

	// Cleared executable bit is re-asserted without rewriting content.
	if err := os.Chmod(upPath, 0o600); err != nil {
		t.Fatal(err)
	}
	upMtime = mtime(upPath)
	time.Sleep(10 * time.Millisecond)
	if err := svc.EnsureL2TPAccountingHooks(); err != nil {
		t.Fatalf("Ensure after chmod: %v", err)
	}
	if st, _ := os.Stat(upPath); st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("hook %s must be executable again, mode %v", upPath, st.Mode())
	}
	if !mtime(upPath).Equal(upMtime) {
		t.Fatal("re-asserting the executable bit must not rewrite the hook")
	}
}

// TestL2TPHookScriptsMatchParsers runs the rendered hooks exactly as
// pppd would (sh <hook> <iface> … <peer>) and feeds what they spool to
// the parsers SyncAccounting uses — the contract the whole L2TP
// accounting pipeline rests on.
func TestL2TPHookScriptsMatchParsers(t *testing.T) {
	root := t.TempDir()
	upPath, downPath, _ := setL2TPHookTestPaths(t, root)
	svc := NewL2TPService()
	if err := svc.EnsureL2TPAccountingHooks(); err != nil {
		t.Fatalf("EnsureL2TPAccountingHooks: %v", err)
	}

	// ip-up: $1=interface, $5=peer address, $PEERNAME=authenticated user.
	up := exec.Command("sh", upPath, "ppp0", "x", "x", "x", "203.0.113.9")
	up.Env = append(os.Environ(), "PEERNAME=l2-bob")
	if out, err := up.CombinedOutput(); err != nil {
		t.Fatalf("ip-up hook: %v: %s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(l2tpSessionsDir(), "ppp0.json"))
	if err != nil {
		t.Fatalf("ip-up hook must spool sessions/ppp0.json: %v", err)
	}
	start, err := parseL2TPSessionStart(raw)
	if err != nil {
		t.Fatalf("spooled start record must parse: %v (raw %q)", err, string(raw))
	}
	if start.User != "l2-bob" || start.Interface != "ppp0" || start.Remote != "203.0.113.9" || start.Since <= 0 {
		t.Fatalf("start record = %+v, want user l2-bob / ppp0 / 203.0.113.9 / since>0", start)
	}

	// ip-down: the interface is already gone in the test env, so the
	// counters fall back to zeros (the documented loss window) — the
	// record must still parse and drop the start record.
	down := exec.Command("sh", downPath, "ppp0", "x", "x", "x", "203.0.113.9")
	down.Env = append(os.Environ(), "PEERNAME=l2-bob")
	if out, err := down.CombinedOutput(); err != nil {
		t.Fatalf("ip-down hook: %v: %s", err, out)
	}
	entries, err := os.ReadDir(l2tpFinalDir())
	if err != nil || len(entries) != 1 {
		t.Fatalf("ip-down hook must spool exactly one final record, got %v err %v", entries, err)
	}
	raw, err = os.ReadFile(filepath.Join(l2tpFinalDir(), entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	fin, err := parseL2TPFinalRecord(raw)
	if err != nil {
		t.Fatalf("spooled final record must parse: %v (raw %q)", err, string(raw))
	}
	if fin.User != "l2-bob" || fin.Interface != "ppp0" || fin.Rx != 0 || fin.Tx != 0 {
		t.Fatalf("final record = %+v, want user l2-bob / ppp0 / rx 0 / tx 0", fin)
	}
	if _, err := os.Stat(filepath.Join(l2tpSessionsDir(), "ppp0.json")); !os.IsNotExist(err) {
		t.Fatal("ip-down hook must remove the start record")
	}
}

// writeFakeIfaceCounters seeds a fake /sys/class/net tree for one
// interface (l2tpSysNetDir is overridable for exactly this).
func writeFakeIfaceCounters(t *testing.T, sysRoot, iface string, rx, tx int64) {
	t.Helper()
	dir := filepath.Join(sysRoot, iface, "statistics")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rx_bytes"), []byte(strconv.FormatInt(rx, 10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tx_bytes"), []byte(strconv.FormatInt(tx, 10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSyncAccountingFoldsL2TPLiveSession is the defect #1/#2 end-to-end
// repro at the service layer: with the hooks' spool records present, a
// live PPP session must fold its interface counters into the user
// totals, create the l2_tp_sessions row the online surfaces and
// KillClient read, and settle cleanly on its final record.
func TestSyncAccountingFoldsL2TPLiveSession(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	root := t.TempDir()
	_, _, _ = setL2TPHookTestPaths(t, root)
	sysRoot := filepath.Join(root, "sys")
	oldSysNet := l2tpSysNetDir
	l2tpSysNetDir = sysRoot
	t.Cleanup(func() { l2tpSysNetDir = oldSysNet })
	if err := os.MkdirAll(l2tpSessionsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(l2tpFinalDir(), 0o755); err != nil {
		t.Fatal(err)
	}

	user := &model.L2TPUser{Name: "l2-bob", Password: "pw", Enable: true}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	since := time.Now().Unix()
	writeFakeIfaceCounters(t, sysRoot, "ppp3", 1000, 2000)
	start, _ := json.Marshal(l2tpSessionStart{User: "l2-bob", Interface: "ppp3", Remote: "203.0.113.9", Since: since})
	if err := os.WriteFile(filepath.Join(l2tpSessionsDir(), "ppp3.json"), start, 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewL2TPService()
	if err := svc.SyncAccounting(); err != nil {
		t.Fatalf("SyncAccounting (live): %v", err)
	}
	var got model.L2TPUser
	if err := db.First(&got, user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Up != 1000 || got.Down != 2000 {
		t.Fatalf("first sighting must fold live counters, got up=%d down=%d", got.Up, got.Down)
	}
	var row model.L2TPSession
	if err := db.Where("name = ? AND interface = ?", "l2-bob", "ppp3").First(&row).Error; err != nil {
		t.Fatalf("live session must create an l2_tp_sessions row: %v", err)
	}
	if row.Ended || row.LastRx != 1000 || row.LastTx != 2000 || row.ConnectedAt != since {
		t.Fatalf("session row = %+v, want live row last 1000/2000 since %d", row, since)
	}
	// The online surfaces read this row: the user must resolve online.
	keys := ModuleOnlineRowKeys()
	found := false
	for _, k := range keys {
		if k == "l2-bob" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ModuleOnlineRowKeys = %v, want l2-bob online while the session lives", keys)
	}

	// More traffic on the same interface folds in as a delta only.
	writeFakeIfaceCounters(t, sysRoot, "ppp3", 1500, 2600)
	if err := svc.SyncAccounting(); err != nil {
		t.Fatalf("SyncAccounting (delta): %v", err)
	}
	if err := db.First(&got, user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Up != 1500 || got.Down != 2600 {
		t.Fatalf("second pass must fold only the delta, got up=%d down=%d", got.Up, got.Down)
	}

	// Session ends: the ip-down final record settles the remainder and
	// the session row + start record disappear.
	final, _ := json.Marshal(l2tpFinalRecord{User: "l2-bob", Interface: "ppp3", Rx: 1800, Tx: 3000, At: time.Now().Unix()})
	if err := os.WriteFile(filepath.Join(l2tpFinalDir(), "ppp3-1.json"), final, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncAccounting(); err != nil {
		t.Fatalf("SyncAccounting (final): %v", err)
	}
	if err := db.First(&got, user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Up != 1800 || got.Down != 3000 {
		t.Fatalf("final record must add only the remainder, got up=%d down=%d", got.Up, got.Down)
	}
	var rows int64
	db.Model(&model.L2TPSession{}).Where("name = ?", "l2-bob").Count(&rows)
	if rows != 0 {
		t.Fatalf("session row must be deleted after the final record, got %d", rows)
	}
	if _, err := os.Stat(filepath.Join(l2tpSessionsDir(), "ppp3.json")); !os.IsNotExist(err) {
		t.Fatal("start record must be removed after finalization")
	}
	keys = ModuleOnlineRowKeys()
	for _, k := range keys {
		if k == "l2-bob" {
			t.Fatalf("ModuleOnlineRowKeys = %v, want l2-bob offline after the session ends", keys)
		}
	}
	if !strings.Contains(renderL2TPIPUpHook(), l2tpSessionsDir()) || !strings.Contains(renderL2TPIPDownHook(), l2tpFinalDir()) {
		t.Fatal("rendered hooks must embed the spool directories")
	}
}

func TestL2TPDownPrefersFinalPPPDStatsAndFallsBack(t *testing.T) {
	root := t.TempDir()
	_, down, _ := setL2TPHookTestPaths(t, root)
	old := l2tpSysNetDir
	l2tpSysNetDir = filepath.Join(root, "sys")
	t.Cleanup(func() { l2tpSysNetDir = old })
	writeFakeIfaceCounters(t, l2tpSysNetDir, "ppp77", 123, 456)
	if err := NewL2TPService().EnsureL2TPAccountingHooks(); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		recv, sent string
		rx, tx     int64
	}{
		{"000789", "950", 789, 950},
		{"", "not-a-number", 123, 456},
	} {
		cmd := exec.Command("sh", down, "ppp77")
		cmd.Env = append(os.Environ(), "PEERNAME=qa", "BYTES_RCVD="+tc.recv, "BYTES_SENT="+tc.sent)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("case %d: %s: %v", i, out, err)
		}
		files, err := filepath.Glob(filepath.Join(l2tpFinalDir(), "*.json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("case %d: final files %v (%v)", i, files, err)
		}
		b, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		rec, err := parseL2TPFinalRecord(b)
		if err != nil || rec.Rx != tc.rx || rec.Tx != tc.tx {
			t.Fatalf("case %d: final=%s; want rx=%d tx=%d, error %v", i, b, tc.rx, tc.tx, err)
		}
		if err := os.Remove(files[0]); err != nil {
			t.Fatal(err)
		}
	}
}
