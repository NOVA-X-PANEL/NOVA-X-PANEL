package service

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// TestOpenVPNConnectHookCertOnlyMatrix runs the REAL client-connect /
// client-disconnect hook (openvpnAuthPyScript) against the environment
// shapes the daemon actually produces for a userpass inbound.
//
// The regression being pinned: with "username-as-common-name" in the
// daemon config, a certificate-only client (who presents no username)
// arrived at this hook with common_name EMPTY and was rejected with
// "User '' not in DB", even though the verify hook had accepted its
// certificate. The renderer no longer emits that directive, so the
// daemon now passes the certificate CN as common_name — the shape the
// "cert-only via CN" case below exercises end to end (accept + session
// row + disconnect accounting). The empty-identity shape is kept in
// the matrix to document that the hook still fails closed on it: the
// fix lives in the config, not in trusting an empty identity.
func TestOpenVPNConnectHookCertOnlyMatrix(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "openvpn-auth.py")
	if err := os.WriteFile(scriptPath, []byte(openvpnAuthPyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "x-ui.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE open_vpn_users (
		name TEXT, password TEXT, enable INTEGER,
		expiry_time INTEGER, total_gb INTEGER, limit_ip INTEGER,
		up INTEGER, down INTEGER, updated_at INTEGER,
		cert_only INTEGER DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	users := []struct {
		name, password string
		enable         int
		certOnly       int
	}{
		{"certonly", "", 1, 1},
		{"certdisabled", "", 0, 1},
		{"withpw", "s3cret", 1, 0},
	}
	for _, u := range users {
		if _, err := db.Exec(
			`INSERT INTO open_vpn_users (name, password, enable, expiry_time, total_gb, limit_ip, up, down, updated_at, cert_only)
			 VALUES (?, ?, ?, 0, 0, 0, 0, 0, 0, ?)`, u.name, u.password, u.enable, u.certOnly); err != nil {
			t.Fatal(err)
		}
	}

	run := func(env map[string]string) int {
		cmd := exec.Command(python, scriptPath)
		cmdEnv := []string{
			"PATH=" + os.Getenv("PATH"),
			"XUI_DB_PATH=" + dbPath,
			"untrusted_ip=127.0.0.1",
			"untrusted_port=54321",
			"ifconfig_pool_remote_ip=10.8.0.2",
		}
		for k, v := range env {
			cmdEnv = append(cmdEnv, k+"="+v)
		}
		cmd.Env = cmdEnv
		err := cmd.Run()
		if err == nil {
			return 0
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode()
		}
		t.Fatalf("hook run failed: %v", err)
		return -1
	}
	connect := map[string]string{"script_type": "client-connect"}

	sessionCount := func(name string) int {
		var n int
		row := db.QueryRow(`SELECT COUNT(*) FROM open_vpn_sessions WHERE LOWER(name) = LOWER(?)`, name)
		if err := row.Scan(&n); err != nil {
			t.Fatalf("count sessions: %v", err)
		}
		return n
	}

	// Certificate-only, post-fix daemon shape: common_name is the
	// certificate CN, no username presented. Must be ACCEPTED and a
	// session row recorded.
	if code := run(mergeEnv(connect, map[string]string{"common_name": "certonly", "username": ""})); code != 0 {
		t.Fatalf("cert-only connect via cert CN: exit %d, want 0", code)
	}
	if n := sessionCount("certonly"); n != 1 {
		t.Fatalf("cert-only connect recorded %d session rows, want 1", n)
	}

	// Certificate-only, pre-fix daemon shape: common_name emptied by
	// username-as-common-name. The hook fails closed (this is the
	// exact rejection the config fix eliminates at the source).
	if code := run(mergeEnv(connect, map[string]string{"common_name": "", "username": ""})); code != 1 {
		t.Fatalf("empty-identity connect: exit %d, want 1", code)
	}

	// Certificate-only but the account is disabled.
	if code := run(mergeEnv(connect, map[string]string{"common_name": "certdisabled", "username": ""})); code != 1 {
		t.Fatalf("disabled cert-only connect: exit %d, want 1", code)
	}

	// Certificate CN with no DB row (deleted user / foreign cert).
	if code := run(mergeEnv(connect, map[string]string{"common_name": "ghost", "username": ""})); code != 1 {
		t.Fatalf("unknown-user connect: exit %d, want 1", code)
	}

	// Username+password user, post-fix shape: common_name is the cert
	// CN (== user name) and the username was presented. Accepted.
	if code := run(mergeEnv(connect, map[string]string{"common_name": "withpw", "username": "withpw"})); code != 0 {
		t.Fatalf("userpass connect: exit %d, want 0", code)
	}

	// Username+password user whose stored password exists but who
	// presented NO credentials at the connect stage (auth bypass
	// attempt): the hook's guard must still reject.
	if code := run(mergeEnv(connect, map[string]string{"common_name": "withpw", "username": ""})); code != 1 {
		t.Fatalf("userpass connect without credentials: exit %d, want 1", code)
	}

	// Disconnect accounting for the certificate-only session: byte
	// counters land on the user row and the session row is removed.
	if code := run(map[string]string{
		"script_type":    "client-disconnect",
		"common_name":    "certonly",
		"username":       "",
		"bytes_received": "111",
		"bytes_sent":     "222",
	}); code != 0 {
		t.Fatalf("cert-only disconnect: exit %d, want 0", code)
	}
	var up, down int64
	if err := db.QueryRow(`SELECT up, down FROM open_vpn_users WHERE name = 'certonly'`).Scan(&up, &down); err != nil {
		t.Fatal(err)
	}
	if up != 111 || down != 222 {
		t.Fatalf("cert-only disconnect accounting: up=%d down=%d, want 111/222", up, down)
	}
	if n := sessionCount("certonly"); n != 0 {
		t.Fatalf("cert-only disconnect left %d session rows, want 0", n)
	}
}

func mergeEnv(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// D5: the live poll (ApplyLiveSessionDeltas) credits deltas as the
// session runs, and the disconnect hook used to credit the FULL
// session totals on top — every byte counted twice (live sample:
// 3231/3248 while connected, 6470/6482 in the DB after disconnect).
// The hook must credit only the remainder not yet counted. When no
// session row exists (e.g. the panel restarted mid-session) the full
// totals are still credited — the old behaviour, since nothing was
// polled.
func TestOpenVPNConnectHookDisconnectCreditsRemainderOnly(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "openvpn-auth.py")
	if err := os.WriteFile(scriptPath, []byte(openvpnAuthPyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "x-ui.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE open_vpn_users (
		name TEXT, password TEXT, enable INTEGER,
		expiry_time INTEGER, total_gb INTEGER, limit_ip INTEGER,
		up INTEGER, down INTEGER, updated_at INTEGER,
		cert_only INTEGER DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE open_vpn_sessions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL, real_ip TEXT NOT NULL, real_port TEXT NOT NULL,
		virtual_ip TEXT DEFAULT '', last_rx INTEGER DEFAULT 0, last_tx INTEGER DEFAULT 0,
		connected_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	// The live poll already credited 3000/3100 to the user row and
	// left the same values in the session row's last_rx/last_tx.
	if _, err := db.Exec(
		`INSERT INTO open_vpn_users (name, password, enable, expiry_time, total_gb, limit_ip, up, down, updated_at, cert_only)
		 VALUES ('d5user', '', 1, 0, 0, 0, 3000, 3100, 0, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO open_vpn_sessions (name, real_ip, real_port, virtual_ip, last_rx, last_tx, connected_at, updated_at)
		 VALUES ('d5user', '127.0.0.1', '54321', '10.8.0.2', 3000, 3100, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	// No session row at all for this user (panel restarted mid-session).
	if _, err := db.Exec(
		`INSERT INTO open_vpn_users (name, password, enable, expiry_time, total_gb, limit_ip, up, down, updated_at, cert_only)
		 VALUES ('d5norow', '', 1, 0, 0, 0, 0, 0, 0, 1)`); err != nil {
		t.Fatal(err)
	}

	run := func(env map[string]string) int {
		cmd := exec.Command(python, scriptPath)
		cmdEnv := []string{
			"PATH=" + os.Getenv("PATH"),
			"XUI_DB_PATH=" + dbPath,
			"untrusted_ip=127.0.0.1",
			"untrusted_port=54321",
			"ifconfig_pool_remote_ip=10.8.0.2",
		}
		for k, v := range env {
			cmdEnv = append(cmdEnv, k+"="+v)
		}
		cmd.Env = cmdEnv
		err := cmd.Run()
		if err == nil {
			return 0
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode()
		}
		t.Fatalf("hook run failed: %v", err)
		return -1
	}

	// Session totals 3231/3248 with 3000/3100 already polled: only
	// the 231/148 remainder may land, for a final 3231/3248.
	if code := run(map[string]string{
		"script_type":    "client-disconnect",
		"common_name":    "d5user",
		"username":       "",
		"bytes_received": "3231",
		"bytes_sent":     "3248",
	}); code != 0 {
		t.Fatalf("disconnect: exit %d, want 0", code)
	}
	var up, down int64
	if err := db.QueryRow(`SELECT up, down FROM open_vpn_users WHERE name = 'd5user'`).Scan(&up, &down); err != nil {
		t.Fatal(err)
	}
	if up != 3231 || down != 3248 {
		t.Fatalf("disconnect accounting: up=%d down=%d, want 3231/3248 (double-count would be 6231/6348)", up, down)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM open_vpn_sessions WHERE name = 'd5user'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("disconnect left %d session rows, want 0", n)
	}

	// No session row: the full totals are credited (nothing polled).
	if code := run(map[string]string{
		"script_type":    "client-disconnect",
		"common_name":    "d5norow",
		"username":       "",
		"bytes_received": "500",
		"bytes_sent":     "600",
	}); code != 0 {
		t.Fatalf("no-row disconnect: exit %d, want 0", code)
	}
	if err := db.QueryRow(`SELECT up, down FROM open_vpn_users WHERE name = 'd5norow'`).Scan(&up, &down); err != nil {
		t.Fatal(err)
	}
	if up != 500 || down != 600 {
		t.Fatalf("no-row disconnect accounting: up=%d down=%d, want 500/600", up, down)
	}
}

// TestOpenVPNConnectHookDisconnectSkipsUnauthenticated pins 5(a):
// OpenVPN runs client-disconnect for failed authentications too, with
// bytes_received/sent holding the TLS handshake bytes (~3 KB) and no
// tunnel IP ever assigned. Crediting those inflated the user's totals
// by one handshake per failed AUTH_FAILED dial. A disconnect with no
// ifconfig_pool_remote_ip must credit NOTHING; the same disconnect
// WITH a tunnel IP (a real session) still credits its totals.
func TestOpenVPNConnectHookDisconnectSkipsUnauthenticated(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "openvpn-auth.py")
	if err := os.WriteFile(scriptPath, []byte(openvpnAuthPyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "x-ui.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE open_vpn_users (
		name TEXT, password TEXT, enable INTEGER,
		expiry_time INTEGER, total_gb INTEGER, limit_ip INTEGER,
		up INTEGER, down INTEGER, updated_at INTEGER,
		cert_only INTEGER DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE open_vpn_sessions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL, real_ip TEXT NOT NULL, real_port TEXT NOT NULL,
		virtual_ip TEXT DEFAULT '', last_rx INTEGER DEFAULT 0, last_tx INTEGER DEFAULT 0,
		connected_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO open_vpn_users (name, password, enable, expiry_time, total_gb, limit_ip, up, down, updated_at, cert_only)
		 VALUES ('d5fail', 'pw', 1, 0, 0, 0, 0, 0, 0, 0)`); err != nil {
		t.Fatal(err)
	}

	run := func(env map[string]string) int {
		cmd := exec.Command(python, scriptPath)
		cmdEnv := []string{
			"PATH=" + os.Getenv("PATH"),
			"XUI_DB_PATH=" + dbPath,
			"untrusted_ip=127.0.0.1",
			"untrusted_port=54399",
		}
		for k, v := range env {
			cmdEnv = append(cmdEnv, k+"="+v)
		}
		cmd.Env = cmdEnv
		if err := cmd.Run(); err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				return exitErr.ExitCode()
			}
			t.Fatalf("hook run failed: %v", err)
		}
		return 0
	}
	totals := func() (int64, int64) {
		var up, down int64
		if err := db.QueryRow(`SELECT up, down FROM open_vpn_users WHERE name = 'd5fail'`).Scan(&up, &down); err != nil {
			t.Fatal(err)
		}
		return up, down
	}

	// Failed auth: common_name UNDEF, username set, handshake bytes,
	// NO tunnel IP — must credit nothing.
	if code := run(map[string]string{
		"script_type":    "client-disconnect",
		"common_name":    "UNDEF",
		"username":       "d5fail",
		"bytes_received": "3007",
		"bytes_sent":     "2954",
	}); code != 0 {
		t.Fatalf("failed-auth disconnect: exit %d, want 0", code)
	}
	if up, down := totals(); up != 0 || down != 0 {
		t.Fatalf("failed-auth disconnect credited up=%d down=%d, want 0/0", up, down)
	}

	// Same user, real session (tunnel IP assigned): full totals land.
	if code := run(map[string]string{
		"script_type":             "client-disconnect",
		"common_name":             "d5fail",
		"username":                "d5fail",
		"bytes_received":          "500",
		"bytes_sent":              "600",
		"ifconfig_pool_remote_ip": "10.8.0.2",
	}); code != 0 {
		t.Fatalf("real disconnect: exit %d, want 0", code)
	}
	if up, down := totals(); up != 500 || down != 600 {
		t.Fatalf("real disconnect: up=%d down=%d, want 500/600", up, down)
	}
}
