package service

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestParseOcctlUsersArrayForm(t *testing.T) {
	raw := []byte(`[
		{"Username":"alice","SessionID":"abc123","IPv4":"10.11.0.2","RX":1024,"TX":2048,"_ConnectedAt":1735732800},
		{"username":"bob","id":"def456","remote_ip":"1.2.3.4","rx":0,"tx":0}
	]`)
	users, err := ParseOcctlUsers(raw)
	if err != nil {
		t.Fatalf("ParseOcctlUsers: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("expected 2 users, got %d", len(users))
	}
	if users[0].Name != "alice" || users[0].SessionId != "abc123" || users[0].VirtualIp != "10.11.0.2" {
		t.Fatalf("unexpected first user: %+v", users[0])
	}
	if users[0].BytesReceived != 1024 || users[0].BytesSent != 2048 {
		t.Fatalf("RX must map to BytesReceived (up) and TX to BytesSent (down), got %d/%d",
			users[0].BytesReceived, users[0].BytesSent)
	}
	if users[0].ConnectedAt != 1735732800 {
		t.Fatalf("expected _ConnectedAt epoch, got %d", users[0].ConnectedAt)
	}
	if users[1].Name != "bob" || users[1].SessionId != "def456" || users[1].RealAddress != "1.2.3.4" {
		t.Fatalf("unexpected second user: %+v", users[1])
	}
}

func TestParseOcctlUsersUsesRawByteCounters(t *testing.T) {
	// Stock occtl emits both numeric byte strings and an additional
	// human-readable rendering for each counter.
	raw := []byte(`[{"Username":"alice","ID":23,"RX":"524288","TX":"2097152","_RX":"524.3KB","_TX":"2.1MB"}]`)
	for range 100 {
		users, err := ParseOcctlUsers(raw)
		if err != nil {
			t.Fatal(err)
		}
		if len(users) != 1 || users[0].BytesReceived != 524288 || users[0].BytesSent != 2097152 {
			t.Fatalf("must account raw byte counters, got %+v", users)
		}
	}
}

func TestParseOcctlUsersWrappedAndStringCounters(t *testing.T) {
	raw := []byte(`{"users":[{"Username":"carol","SessionID":"s1","BytesIn":"5000","BytesOut":"7000"}]}`)
	users, err := ParseOcctlUsers(raw)
	if err != nil {
		t.Fatalf("ParseOcctlUsers: %v", err)
	}
	if len(users) != 1 || users[0].BytesReceived != 5000 || users[0].BytesSent != 7000 {
		t.Fatalf("string counters must parse, got %+v", users)
	}

	if _, err := ParseOcctlUsers([]byte(`not json`)); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if users, err := ParseOcctlUsers([]byte(`[]`)); err != nil || len(users) != 0 {
		t.Fatalf("empty array must parse to zero users, got %v %v", users, err)
	}
	if users, err := ParseOcctlUsers(nil); err != nil || len(users) != 0 {
		t.Fatalf("empty output must parse to zero users, got %v %v", users, err)
	}
}

func TestCertPinSHA1(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "pin-test"},
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	pin, err := CertPinSHA1(pemBytes)
	if err != nil {
		t.Fatalf("CertPinSHA1: %v", err)
	}
	sum := sha1.Sum(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	if pin != strings.Join(parts, ":") {
		t.Fatalf("pin mismatch:\n got %s\nwant %s", pin, strings.Join(parts, ":"))
	}
	if _, err := CertPinSHA1([]byte("no pem here")); err == nil {
		t.Fatal("expected error for non-PEM input")
	}
}

func TestParseOcservDisconnectRecord(t *testing.T) {
	rec, err := parseOcservDisconnectRecord([]byte(`{"user":"alice","bytes_in":100,"bytes_out":200,"duration":60,"at":1735732800}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if rec.User != "alice" || rec.BytesIn != 100 || rec.BytesOut != 200 || rec.At != 1735732800 {
		t.Fatalf("unexpected record: %+v", rec)
	}
	if _, err := parseOcservDisconnectRecord([]byte(`{"user":""}`)); err == nil {
		t.Fatal("expected error for empty user")
	}
}

func TestOpenConnectPartialPollKeepsMissingSessionBaseline(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	client := model.OpenConnectUser{Name: "test-client", Password: "fixture-only", Enable: true}
	if err := db.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewOpenConnectService()
	sample := OpenConnectLiveSession{Name: client.Name, SessionId: "sess1", BytesReceived: 200, BytesSent: 500}
	if err := svc.ApplyLiveSessionDeltas([]OpenConnectLiveSession{sample}); err != nil {
		t.Fatal(err)
	}
	if err := svc.applyLiveSessionDeltas(nil, false); err != nil {
		t.Fatal(err)
	}
	sample.BytesReceived, sample.BytesSent = 240, 560
	for range 2 {
		if err := svc.ApplyLiveSessionDeltas([]OpenConnectLiveSession{sample}); err != nil {
			t.Fatal(err)
		}
	}
	var got model.OpenConnectUser
	if err := db.First(&got, client.Id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Up != 240 || got.Down != 560 {
		t.Fatalf("got upload/download = %d/%d, want 240/560", got.Up, got.Down)
	}
}

func TestOpenConnectTrafficWriteFailureRollsBackBaseline(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	client := model.OpenConnectUser{Name: "test-client", Password: "fixture-only", Enable: true}
	if err := db.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TRIGGER reject_test_traffic BEFORE UPDATE ON open_connect_users
		BEGIN SELECT RAISE(ABORT, 'fixture write failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewOpenConnectService()
	sample := []OpenConnectLiveSession{{Name: client.Name, SessionId: "sess1", BytesReceived: 200, BytesSent: 500}}
	if err := svc.ApplyLiveSessionDeltas(sample); err == nil {
		t.Fatal("traffic write failure must be returned")
	}
	var rows int64
	if err := db.Model(&model.OpenConnectSession{}).Count(&rows).Error; err != nil || rows != 0 {
		t.Fatalf("failed traffic write persisted a baseline: rows=%d, err=%v", rows, err)
	}
	if err := db.Exec(`DROP TRIGGER reject_test_traffic`).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.ApplyLiveSessionDeltas(sample); err != nil {
		t.Fatal(err)
	}
	var got model.OpenConnectUser
	if err := db.First(&got, client.Id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Up != 200 || got.Down != 500 {
		t.Fatalf("upload/download after retry = %d/%d, want 200/500", got.Up, got.Down)
	}
}

// TestOpenConnectAccountingAndSpool exercises the delta folder and the
// disconnect-spool finalization against a throwaway database: a live
// session counts deltas, ends, and the spool record adds only the
// remainder. A second user's spool record is finalized even while its
// session row is not marked ended yet (the spool pass runs first in the
// job cycle).
func TestOpenConnectAccountingAndSpool(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	alice := &model.OpenConnectUser{Name: "oc-alice", Password: "pw", Enable: true}
	if err := db.Create(alice).Error; err != nil {
		t.Fatal(err)
	}
	bob := &model.OpenConnectUser{Name: "oc-bob", Password: "pw", Enable: true}
	if err := db.Create(bob).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewOpenConnectService()
	loadUser := func(id int) model.OpenConnectUser {
		var u model.OpenConnectUser
		if err := db.First(&u, id).Error; err != nil {
			t.Fatal(err)
		}
		return u
	}

	live := []OpenConnectLiveSession{
		{Name: "oc-alice", SessionId: "sess-1", BytesReceived: 1000, BytesSent: 2000, VirtualIp: "10.11.0.2"},
		{Name: "oc-bob", SessionId: "sess-2", BytesReceived: 500, BytesSent: 700, VirtualIp: "10.11.0.3"},
	}
	if err := svc.ApplyLiveSessionDeltas(live); err != nil {
		t.Fatal(err)
	}
	if got := loadUser(alice.Id); got.Up != 1000 || got.Down != 2000 {
		t.Fatalf("first sync must count full counters, got up=%d down=%d", got.Up, got.Down)
	}

	// Same sessions, grown counters: only deltas are added.
	live[0].BytesReceived = 1500
	live[0].BytesSent = 2600
	live[1].BytesReceived = 800
	live[1].BytesSent = 900
	if err := svc.ApplyLiveSessionDeltas(live); err != nil {
		t.Fatal(err)
	}
	if got := loadUser(alice.Id); got.Up != 1500 || got.Down != 2600 {
		t.Fatalf("second sync must add deltas only, got up=%d down=%d", got.Up, got.Down)
	}

	// Alice disconnects: her session vanishes from occtl (row marked
	// ended), Bob stays connected.
	if err := svc.ApplyLiveSessionDeltas(live[1:]); err != nil {
		t.Fatal(err)
	}

	spool := t.TempDir()
	ocservSpoolDirOverride = spool
	t.Cleanup(func() { ocservSpoolDirOverride = "" })
	writeRec := func(name string, rec ocservDisconnectRecord) {
		data, _ := json.Marshal(rec)
		if err := os.WriteFile(filepath.Join(spool, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Alice final totals 1800/3000 → remainder 300/400 over counted deltas.
	writeRec("a.json", ocservDisconnectRecord{User: "oc-alice", BytesIn: 1800, BytesOut: 3000, At: time.Now().Unix()})
	// Bob final totals 1000/1200 → remainder 200/300, finalized against
	// his still-open session row via the spool-first fallback.
	writeRec("b.json", ocservDisconnectRecord{User: "oc-bob", BytesIn: 1000, BytesOut: 1200, At: time.Now().Unix()})

	svc.processDisconnectSpool()

	if got := loadUser(alice.Id); got.Up != 1800 || got.Down != 3000 {
		t.Fatalf("spool must add the remainder for alice, got up=%d down=%d", got.Up, got.Down)
	}
	if got := loadUser(bob.Id); got.Up != 1000 || got.Down != 1200 {
		t.Fatalf("spool must finalize bob's open row too, got up=%d down=%d", got.Up, got.Down)
	}
	var sessions int64
	db.Model(&model.OpenConnectSession{}).Count(&sessions)
	if sessions != 0 {
		t.Fatalf("session rows must be deleted after finalization, got %d", sessions)
	}
}

func TestRenderOcservConfig(t *testing.T) {
	conf := RenderOcservConfig(OpenConnectSettings{TCPPort: 8443, UDPPort: 8443, Subnet: "10.11.0.0/24"})
	for _, want := range []string{
		"tcp-port = 8443",
		`auth = "plain[passwd=/etc/ocserv/ocpasswd]"`,
		"cookie-timeout = 300",
		"ipv4-network = 10.11.0.0/24",
		"config-per-user = /etc/ocserv/config-per-user",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("config missing %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "camouflage") {
		t.Fatal("camouflage block must be omitted without a secret")
	}
	conf2 := RenderOcservConfig(OpenConnectSettings{TCPPort: 443, UDPPort: 443, Subnet: "10.11.0.0/24", CamouflageSecret: "s3cret"})
	if !strings.Contains(conf2, `camouflage-secret = "s3cret"`) {
		t.Fatal("camouflage block must appear with a secret")
	}
}

func TestOpenConnectRawSamplesDriveUsageAndQuota(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	user := model.OpenConnectUser{Name: "alice", Password: "pw", Enable: true, TotalGB: 1}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewOpenConnectService()
	for _, sample := range []struct {
		rx, tx   int64
		breached bool
	}{
		{rx: 1 << 19, tx: 1 << 21},
		{rx: 1 << 19, tx: 1 << 21}, // repeated snapshot must not add traffic
		{rx: 1 << 18 * 3, tx: 1 << 22},
		{rx: 1 << 18 * 3, tx: 1 << 30, breached: true},
		{rx: 1 << 18 * 3, tx: 1 << 30, breached: true},
	} {
		raw := []byte(fmt.Sprintf(`[{"Username":"alice","ID":23,"IPv4":"10.11.0.2","RX":"%d","TX":"%d","_RX":"524.3KB","_TX":"2.1MB"}]`, sample.rx, sample.tx))
		live, err := ParseOcctlUsers(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.ApplyLiveSessionDeltas(live); err != nil {
			t.Fatal(err)
		}
		var got model.OpenConnectUser
		if err := db.First(&got, user.Id).Error; err != nil {
			t.Fatal(err)
		}
		if got.Up != sample.rx || got.Down != sample.tx {
			t.Fatalf("RX/upload and TX/download after sample %+v: got %d/%d", sample, got.Up, got.Down)
		}
		now := time.Now().UnixMilli()
		sum := SummarizeIdentity([]ModuleUsageRow{{Up: got.Up, Down: got.Down, TotalGB: got.TotalGB}}, 0, 0, 0, now)
		if sum.Used != sample.rx+sample.tx || sum.Limit != 1<<30 || sum.Breached != sample.breached {
			t.Fatalf("combined quota after sample %+v: got %+v", sample, sum)
		}
	}
}
