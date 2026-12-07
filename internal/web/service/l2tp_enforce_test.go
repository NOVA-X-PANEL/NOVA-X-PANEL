package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// IPsec enforcement round (defect 3 + findings A/B): pool separation,
// L2TP conn following its inbound's enable flag, stale-SA teardown
// selection, and the row-independent L2TP kill fallback.

func TestCIDRsOverlap(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"10.12.0.0/24", "10.13.0.0/24", false},
		{"10.12.0.0/24", "10.12.0.0/24", true},
		{"10.12.0.0/24", "10.12.0.128/25", true},
		{"10.0.0.0/8", "10.12.0.0/24", true},
		{"10.12.0.0/24", "192.168.1.0/24", false},
		{"not-a-cidr", "10.12.0.0/24", false},
		{"", "10.12.0.0/24", false},
	}
	for _, tc := range cases {
		if got := cidrsOverlap(tc.a, tc.b); got != tc.want {
			t.Fatalf("cidrsOverlap(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestResolveIKEv2Pool(t *testing.T) {
	// Explicit non-overlapping pool wins.
	if got := resolveIKEv2Pool(&model.VpnInbound{Subnet: "10.20.0.0/24"}, "10.12.0.0/24"); got != "10.20.0.0/24" {
		t.Fatalf("explicit pool = %q", got)
	}
	// No explicit pool: the dedicated IKEv2 default, never the L2TP pool.
	if got := resolveIKEv2Pool(&model.VpnInbound{}, "10.12.0.0/24"); got != defaultIKEv2Pool {
		t.Fatalf("unset pool = %q, want %q", got, defaultIKEv2Pool)
	}
	if got := resolveIKEv2Pool(nil, "10.12.0.0/24"); got != defaultIKEv2Pool {
		t.Fatalf("nil inbound pool = %q, want %q", got, defaultIKEv2Pool)
	}
	// Explicit pool overlapping the L2TP pool is moved to the default.
	if got := resolveIKEv2Pool(&model.VpnInbound{Subnet: "10.12.0.0/24"}, "10.12.0.0/24"); got != defaultIKEv2Pool {
		t.Fatalf("overlapping explicit pool = %q, want %q", got, defaultIKEv2Pool)
	}
	// Invalid explicit pool falls back to the default.
	if got := resolveIKEv2Pool(&model.VpnInbound{Subnet: "bogus"}, "10.12.0.0/24"); got != defaultIKEv2Pool {
		t.Fatalf("invalid explicit pool = %q, want %q", got, defaultIKEv2Pool)
	}
	// The L2TP pool itself sitting on the default: next fallback wins.
	if got := resolveIKEv2Pool(&model.VpnInbound{}, "10.13.0.0/24"); got != "10.14.0.0/24" {
		t.Fatalf("default-overlap pool = %q, want 10.14.0.0/24", got)
	}
}

// TestRenderIPSecConfTurkeyShape pins the deployed shape: module subnet
// 10.12.0.0/24 (L2TP PPP pool), IKEv2 inbound without its own Subnet —
// the IKEv2 VIP pool must be the separate 10.13.0.0/24, never 10.12.
func TestRenderIPSecConfTurkeyShape(t *testing.T) {
	ikev2 := []model.VpnInbound{
		{Id: 21, Kind: model.VpnInboundKindIKEv2, Name: "ikev2", IsDefault: true, Enable: true, RemoteHost: "85.9.106.174"},
	}
	l2tp := &model.VpnInbound{Id: 20, Kind: model.VpnInboundKindL2TP, Name: "l2tp", IsDefault: true, Enable: true}
	out := RenderIPSecConfMultiWithPool(ikev2, l2tp, "85.9.106.174", "10.12.0.0/24")
	if !strings.Contains(out, "conn L2TP-IPSec\n") {
		t.Fatalf("enabled L2TP conn missing:\n%s", out)
	}
	if !strings.Contains(out, "rightsourceip=10.13.0.0/24") {
		t.Fatalf("IKEv2 pool must be 10.13.0.0/24:\n%s", out)
	}
	if strings.Contains(out, "rightsourceip=10.12.0.0/24") {
		t.Fatalf("IKEv2 pool must never be the L2TP pool 10.12.0.0/24:\n%s", out)
	}
}

func TestConfiguredIPSecConnNames(t *testing.T) {
	ikev2 := []model.VpnInbound{
		{Kind: model.VpnInboundKindIKEv2, Name: "ikev2", IsDefault: true, Enable: true},
		{Kind: model.VpnInboundKindIKEv2, Name: "eu-west", Enable: true},
	}
	l2tp := &model.VpnInbound{Kind: model.VpnInboundKindL2TP, Name: "l2tp", Enable: true}
	want := configuredIPSecConnNames(ikev2, l2tp, true)
	for _, name := range []string{"IKEv2-EAP", "IKEv2-eu-west", "L2TP-IPSec"} {
		if !want[name] {
			t.Fatalf("configured set missing %q: %v", name, want)
		}
	}
	// Disabled L2TP inbound: its conn drops out, IKEv2 stays.
	l2tp.Enable = false
	want = configuredIPSecConnNames(ikev2, l2tp, true)
	if want["L2TP-IPSec"] {
		t.Fatalf("disabled L2TP conn must not be configured: %v", want)
	}
	if !want["IKEv2-EAP"] || !want["IKEv2-eu-west"] {
		t.Fatalf("disabling L2TP must not disturb IKEv2 conns: %v", want)
	}
	// No enabled IKEv2 inbounds: only the L2TP conn.
	want = configuredIPSecConnNames(nil, &model.VpnInbound{Kind: model.VpnInboundKindL2TP, Enable: true}, true)
	if len(want) != 1 || !want["L2TP-IPSec"] {
		t.Fatalf("want only L2TP-IPSec, got %v", want)
	}
	// No registry: the legacy pair.
	want = configuredIPSecConnNames(nil, nil, false)
	if len(want) != 2 || !want["IKEv2-EAP"] || !want["L2TP-IPSec"] {
		t.Fatalf("want legacy pair, got %v", want)
	}
}

func TestStaleIPSecSessions(t *testing.T) {
	live := []IPSecLiveSession{
		{ConnName: "IKEv2-EAP", UniqueId: "48", Identity: "alice"},
		{ConnName: "L2TP-IPSec", UniqueId: "12"},
		{ConnName: "IKEv2-eu-west", UniqueId: "9", Identity: "bob"},
	}
	configured := map[string]bool{"IKEv2-EAP": true, "L2TP-IPSec": true}
	stale := staleIPSecSessions(live, configured)
	if len(stale) != 1 || stale[0].ConnName != "IKEv2-eu-west" {
		t.Fatalf("want only the eu-west SA stale, got %+v", stale)
	}
	if got := staleIPSecSessions(live, map[string]bool{"IKEv2-EAP": true, "L2TP-IPSec": true, "IKEv2-eu-west": true}); len(got) != 0 {
		t.Fatalf("fully configured: want no stale SAs, got %+v", got)
	}
}

// TestL2TPSpoolInterfacesForUser pins the row-independent kill fallback's
// selection: spool records bind interface -> user with no DB row involved.
func TestL2TPSpoolInterfacesForUser(t *testing.T) {
	base := t.TempDir()
	old := l2tpSpoolBaseOverride
	l2tpSpoolBaseOverride = base
	t.Cleanup(func() { l2tpSpoolBaseOverride = old })
	dir := filepath.Join(base, "sessions")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("ppp0.json", `{"user":"Alice","interface":"ppp0","remote":"10.10.1.2","since":1796618000}`)
	write("ppp1.json", `{"user":"bob","interface":"ppp1","remote":"10.10.1.3","since":1796618001}`)
	write("ppp2.json", `{"user":"alice","interface":"ppp2","remote":"10.10.1.4","since":1796618002}`)
	write("junk.json", `not json`)
	write("note.txt", `{"user":"alice","interface":"ppp9","remote":"x","since":1}`)
	got := l2tpSpoolInterfacesForUser("alice")
	if len(got) != 2 || got[0] != "ppp0" || got[1] != "ppp2" {
		t.Fatalf("alice interfaces = %v, want [ppp0 ppp2]", got)
	}
	if got := l2tpSpoolInterfacesForUser("BOB"); len(got) != 1 || got[0] != "ppp1" {
		t.Fatalf("bob interfaces = %v, want [ppp1]", got)
	}
	if got := l2tpSpoolInterfacesForUser("nobody"); len(got) != 0 {
		t.Fatalf("nobody interfaces = %v, want []", got)
	}
}

// TestSyncSecretsDisabledL2TPInboundWithdrawsCreds pins defect 3b's
// secrets half: disabling the L2TP inbound withdraws every chap-secrets
// line (new L2TP dials fail at CHAP), while EAP lines for users entitled
// to an enabled IKEv2 inbound stay; disabling IKEv2 too withdraws the
// EAP lines as well. Re-enable restores the chap lines.
func TestSyncSecretsDisabledL2TPInboundWithdrawsCreds(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	ikev2, l2tp := seedMigratedIPSecPanel(t)
	chapPath, secretsPath := redirectL2TPSecretPaths(t)
	seedL2TPUser(t, "both", "pw-both", []int{ikev2.Id, l2tp.Id})
	seedL2TPUser(t, "l2tponly", "pw-l2tp", []int{l2tp.Id})
	seedL2TPUser(t, "ikev2only", "pw-ikev2", []int{ikev2.Id})
	svc := NewL2TPService()
	sync := func() {
		t.Helper()
		if err := svc.SyncSecrets(); err != nil {
			t.Fatalf("SyncSecrets: %v", err)
		}
	}
	setEnable := func(id int, enable bool) {
		t.Helper()
		if err := database.GetDB().Model(&model.VpnInbound{}).Where("id = ?", id).Update("enable", enable).Error; err != nil {
			t.Fatalf("set enable %d=%v: %v", id, enable, err)
		}
	}

	sync()
	chap := readFile(t, chapPath)
	for _, name := range []string{"both", "l2tponly", "ikev2only"} {
		if !strings.Contains(chap, `"`+name+`" l2tpd`) {
			t.Fatalf("baseline chap-secrets missing %q:\n%s", name, chap)
		}
	}

	setEnable(l2tp.Id, false)
	sync()
	chap = readFile(t, chapPath)
	for _, name := range []string{"both", "l2tponly", "ikev2only"} {
		if strings.Contains(chap, `"`+name+`" l2tpd`) {
			t.Fatalf("disabled L2TP inbound: chap-secrets must not carry %q:\n%s", name, chap)
		}
	}
	secrets := readFile(t, secretsPath)
	for _, name := range []string{"both", "ikev2only"} {
		if !strings.Contains(secrets, name+" : EAP") {
			t.Fatalf("disabled L2TP inbound: EAP line for %q must stay (IKEv2 enabled):\n%s", name, secrets)
		}
	}

	setEnable(ikev2.Id, false)
	sync()
	secrets = readFile(t, secretsPath)
	for _, name := range []string{"both", "l2tponly", "ikev2only"} {
		if strings.Contains(secrets, name+" : EAP") {
			t.Fatalf("both inbounds disabled: EAP line for %q must be gone:\n%s", name, secrets)
		}
	}

	setEnable(l2tp.Id, true)
	setEnable(ikev2.Id, true)
	sync()
	chap = readFile(t, chapPath)
	if !strings.Contains(chap, `"both" l2tpd`) {
		t.Fatalf("re-enable: chap-secrets must carry users again:\n%s", chap)
	}
}
