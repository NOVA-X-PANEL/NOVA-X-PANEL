package service

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestChapSecretsRoundTrip(t *testing.T) {
	users := []l2tpCred{
		{Name: "alice", Password: "pw-one"},
		{Name: "bob", Password: "pw-two"},
	}
	rendered := RenderChapSecrets(users)
	parsed := ParseChapSecrets(rendered)
	if len(parsed) != 2 {
		t.Fatalf("expected 2 entries, got %d from:\n%s", len(parsed), rendered)
	}
	byName := map[string]string{}
	for _, c := range parsed {
		byName[c.Name] = c.Password
	}
	if byName["alice"] != "pw-one" || byName["bob"] != "pw-two" {
		t.Fatalf("round-trip mismatch: %v", byName)
	}
	if got := ParseChapSecrets(RenderChapSecrets(nil)); len(got) != 0 {
		t.Fatalf("empty user set must parse back to zero entries, got %v", got)
	}
}

func TestRenderIPSecSecrets(t *testing.T) {
	out := RenderIPSecSecrets("module-psk", []l2tpCred{{Name: "alice", Password: "pw-one"}})
	if !strings.Contains(out, `%any %any : PSK "module-psk"`) {
		t.Fatalf("missing PSK line:\n%s", out)
	}
	if !strings.Contains(out, `alice : EAP "pw-one"`) {
		t.Fatalf("missing per-user EAP line:\n%s", out)
	}
}

func TestL2TPSubnetPool(t *testing.T) {
	local, first, last, err := subnetPool("10.10.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	// /24: local .1, pool .10.. capped at 240 addresses → .250.
	if local != "10.10.0.1" || first != "10.10.0.10" || last != "10.10.0.250" {
		t.Fatalf("unexpected pool: %s %s-%s", local, first, last)
	}
	if _, _, _, err := subnetPool("not-a-cidr"); err == nil {
		t.Fatal("expected error for invalid CIDR")
	}
	if _, _, _, err := subnetPool("2001:db8::/64"); err == nil {
		t.Fatal("expected error for IPv6 CIDR")
	}
}

func TestValidL2TPSecret(t *testing.T) {
	if !validL2TPSecret("plain-pass_1") {
		t.Fatal("plain password must pass")
	}
	for _, bad := range []string{"has space", `quo"te`, "it's", `back\slash`, ""} {
		if validL2TPSecret(bad) {
			t.Fatalf("expected rejection of %q", bad)
		}
	}
}

func TestGenerateMobileConfig(t *testing.T) {
	conf := GenerateMobileConfig("vpn.example.com", "alice", "pw-one", "shared-psk")
	for _, want := range []string{
		"<string>L2TP</string>",
		"<string>vpn.example.com</string>",
		"<string>alice</string>",
		"<string>pw-one</string>",
		"<string>SharedSecret</string>",
		"com.apple.vpn.managed",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("mobileconfig missing %q", want)
		}
	}
	// PSK travels as base64 <data>.
	enc := base64.StdEncoding.EncodeToString([]byte("shared-psk"))
	if !strings.Contains(conf, "<data>"+enc+"</data>") {
		t.Fatal("PSK must be embedded as base64 data")
	}
	// Deterministic: same input → identical output (stable profile UUIDs).
	if conf2 := GenerateMobileConfig("vpn.example.com", "alice", "pw-one", "shared-psk"); conf != conf2 {
		t.Fatal("mobileconfig generation must be deterministic")
	}
}

// TestGenerateMobileConfigOverridePrimary pins the IPv4 dict with
// OverridePrimary=1 inside the L2TP VPN payload (alongside the PPP/IPSec
// dicts, not as a separate payload): without it iOS may connect but not
// route traffic over the tunnel.
func TestGenerateMobileConfigOverridePrimary(t *testing.T) {
	conf := GenerateMobileConfig("vpn.example.com", "alice", "pw-one", "shared-psk")
	fragment := `<key>IPv4</key>
			<dict>
				<key>OverridePrimary</key>
				<integer>1</integer>
			</dict>`
	if !strings.Contains(conf, fragment) {
		t.Fatalf("L2TP mobileconfig missing IPv4 OverridePrimary fragment:\n%s", conf)
	}
	// The IPv4 dict must live inside the single VPN payload dict: after
	// the PPP settings and before the payload array closes.
	pppIdx := strings.Index(conf, "<key>PPP</key>")
	ipv4Idx := strings.Index(conf, "<key>IPv4</key>")
	arrayEndIdx := strings.Index(conf, "</array>")
	if pppIdx < 0 || ipv4Idx < pppIdx || ipv4Idx > arrayEndIdx {
		t.Fatalf("IPv4 dict must sit inside the VPN payload alongside PPP (ppp=%d ipv4=%d arrayEnd=%d)", pppIdx, ipv4Idx, arrayEndIdx)
	}
	// Exactly one VPN payload — the key must not be a separate payload.
	if n := strings.Count(conf, "com.apple.vpn.managed"); n != 1 {
		t.Fatalf("expected exactly one VPN payload, got %d", n)
	}
}

// TestL2TPServiceMobileConfig checks the service wrapper resolves the
// server + PSK from module settings.
func TestL2TPServiceMobileConfig(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	for k, v := range map[string]string{
		"l2tp_remote_host": "vpn.example.com",
		"l2tp_psk":         "shared-psk",
	} {
		if err := db.Create(&model.Setting{Key: k, Value: v}).Error; err != nil {
			t.Fatal(err)
		}
	}
	user := &model.L2TPUser{Name: "alice", Password: "pw-one", Enable: true}
	conf, err := NewL2TPService().GenerateMobileConfig(user)
	if err != nil {
		t.Fatalf("GenerateMobileConfig: %v", err)
	}
	if !strings.Contains(conf, "<string>vpn.example.com</string>") || !strings.Contains(conf, "<string>alice</string>") {
		t.Fatal("service mobileconfig must carry the configured server and the user")
	}
}

// TestL2TPFinalAccounting drives the ip-down final-record path: a session
// counted 100/200 live, final totals 150/260 → only 50/60 more are added
// and both the session row and the start record are cleaned up.
func TestL2TPFinalAccounting(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	spoolBase := t.TempDir()
	l2tpSpoolBaseOverride = spoolBase
	t.Cleanup(func() { l2tpSpoolBaseOverride = "" })
	if err := os.MkdirAll(l2tpSessionsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(l2tpFinalDir(), 0o755); err != nil {
		t.Fatal(err)
	}

	user := &model.L2TPUser{Name: "l2-alice", Password: "pw", Enable: true, Up: 100, Down: 200}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	since := time.Now().Unix()
	sess := &model.L2TPSession{
		Name: user.Name, Interface: "ppp7", RemoteIp: "1.2.3.4",
		ConnectedAt: since, LastRx: 100, LastTx: 200,
	}
	if err := db.Create(sess).Error; err != nil {
		t.Fatal(err)
	}
	start, _ := json.Marshal(l2tpSessionStart{User: user.Name, Interface: "ppp7", Remote: "1.2.3.4", Since: since})
	if err := os.WriteFile(filepath.Join(l2tpSessionsDir(), "ppp7.json"), start, 0o600); err != nil {
		t.Fatal(err)
	}
	final, _ := json.Marshal(l2tpFinalRecord{User: user.Name, Interface: "ppp7", Rx: 150, Tx: 260, At: time.Now().Unix()})
	if err := os.WriteFile(filepath.Join(l2tpFinalDir(), "ppp7.json"), final, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := NewL2TPService().SyncAccounting(); err != nil {
		t.Fatal(err)
	}

	var got model.L2TPUser
	if err := db.First(&got, user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Up != 150 || got.Down != 260 {
		t.Fatalf("final record must add only the remainder, got up=%d down=%d", got.Up, got.Down)
	}
	var rows int64
	db.Model(&model.L2TPSession{}).Where("name = ?", user.Name).Count(&rows)
	if rows != 0 {
		t.Fatalf("session row must be deleted, got %d", rows)
	}
	if _, err := os.Stat(filepath.Join(l2tpSessionsDir(), "ppp7.json")); !os.IsNotExist(err) {
		t.Fatal("start record must be removed after finalization")
	}
	if _, err := os.Stat(filepath.Join(l2tpFinalDir(), "ppp7.json")); !os.IsNotExist(err) {
		t.Fatal("final record must be consumed")
	}
}
