package service

import (
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestDefaultIKEv2InboundKeepsCertPathAndUsesInboundIdentity(t *testing.T) {
	ib := model.VpnInbound{IsDefault: true, Enable: true, RemoteHost: " public.example.test "}
	moduleHost := "module.example.test"
	host := ikev2ConfiguredHost(&ib, moduleHost)
	if host != "public.example.test" || ikev2CertPath(&ib) != l2tpServerCertPath {
		t.Fatalf("default certificate target = %q, %q", host, ikev2CertPath(&ib))
	}
	conf := RenderIPSecConfMulti([]model.VpnInbound{ib}, nil, moduleHost)
	if !strings.Contains(conf, "leftid="+host+"\n") || !strings.Contains(conf, "leftcert="+l2tpServerCertPath+"\n") {
		t.Fatalf("default IKEv2 responder does not use matching identity and path: %s", conf)
	}
	ib.RemoteHost = " "
	if got := ikev2ConfiguredHost(&ib, moduleHost); got != moduleHost {
		t.Fatalf("missing inbound host = %q, want %q", got, moduleHost)
	}
}

func TestIKEv2TrafficTracksConcurrentSAsAndRepeatedPolls(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	client := model.L2TPUser{Name: "test-client", Password: "fixture-only", Enable: true}
	if err := db.Create(&client).Error; err != nil {
		t.Fatal(err)
	}
	const iface = "ikev2:IKEv2-EAP"
	observe := func(id string, rx, tx int64) {
		t.Helper()
		sample := IPSecLiveSession{UniqueId: id, Identity: client.Name, BytesIn: rx, BytesOut: tx}
		if err := foldIKEv2Traffic(db, iface, sample, 100, 100_000); err != nil {
			t.Fatal(err)
		}
	}
	observe("10", 100, 300)
	observe("11", 150, 400)
	observe("11", 150, 400)
	observe("10", 100, 300)
	observe("11", 180, 420)
	observe("10", 175, 340)
	var got model.L2TPUser
	if err := db.First(&got, client.Id).Error; err != nil {
		t.Fatal(err)
	}
	if got.Up != 355 || got.Down != 760 {
		t.Fatalf("got upload/download = %d/%d, want 355/760", got.Up, got.Down)
	}
	var count int64
	if err := db.Model(&model.L2TPSession{}).Where("interface = ? AND ended = ?", iface, false).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("live SA baselines = %d, err=%v", count, err)
	}
}

func TestRenderIPSecConfMulti(t *testing.T) {
	ikev2 := []model.VpnInbound{
		{Id: 1, Kind: model.VpnInboundKindIKEv2, Name: "ikev2", IsDefault: true, Enable: true},
		{Id: 2, Kind: model.VpnInboundKindIKEv2, Name: "eu-west", Enable: true, RemoteHost: "eu.example.com"},
	}
	l2tp := &model.VpnInbound{
		Id: 3, Kind: model.VpnInboundKindL2TP, Name: "l2tp", IsDefault: true, Enable: true,
		Settings: `{"psk":"inbound-psk","dns1":"9.9.9.9","dns2":"1.0.0.1"}`,
	}
	out := RenderIPSecConfMulti(ikev2, l2tp, "vpn.example.com")

	// Both IKEv2 conns: default keeps the historic name, named inbound gets
	// the IKEv2-<Name> form.
	if !strings.Contains(out, "conn IKEv2-EAP\n") {
		t.Fatalf("default IKEv2 conn missing:\n%s", out)
	}
	if !strings.Contains(out, "conn IKEv2-eu-west\n") {
		t.Fatalf("named IKEv2 conn missing:\n%s", out)
	}
	// Per-inbound cert paths.
	if !strings.Contains(out, "leftcert=/etc/ipsec.d/certs/nova-server.pem") {
		t.Fatalf("default cert path missing:\n%s", out)
	}
	if !strings.Contains(out, "leftcert=/etc/ipsec.d/certs/eu-west.pem") {
		t.Fatalf("named cert path missing:\n%s", out)
	}
	// leftid: inbound RemoteHost wins, otherwise the server host.
	if !strings.Contains(out, "leftid=eu.example.com") {
		t.Fatalf("named inbound leftid missing:\n%s", out)
	}
	if !strings.Contains(out, "leftid=vpn.example.com") {
		t.Fatalf("default leftid must fall back to server host:\n%s", out)
	}
	// Exactly one L2TP conn.
	if n := strings.Count(out, "conn L2TP-IPSec"); n != 1 {
		t.Fatalf("expected exactly one L2TP conn, got %d:\n%s", n, out)
	}
	// L2TP inbound DNS settings reach the IKEv2 conns.
	if !strings.Contains(out, "rightdns=9.9.9.9,1.0.0.1") {
		t.Fatalf("inbound DNS missing:\n%s", out)
	}
	// The legacy wrapper still renders the same default conn name.
	if legacy := RenderIPSecConf("vpn.example.com"); !strings.Contains(legacy, "conn IKEv2-EAP\n") ||
		!strings.Contains(legacy, "conn L2TP-IPSec\n") {
		t.Fatalf("legacy RenderIPSecConf changed shape:\n%s", legacy)
	}

	// A disabled L2TP inbound renders no L2TP conn (defect 3b), and a
	// missing one renders none either in the multi path.
	disabled := *l2tp
	disabled.Enable = false
	if out := RenderIPSecConfMulti(ikev2, &disabled, "vpn.example.com"); strings.Contains(out, "conn L2TP-IPSec") {
		t.Fatalf("disabled L2TP inbound must render no L2TP conn:\n%s", out)
	}
	if out := RenderIPSecConfMulti(ikev2, nil, "vpn.example.com"); strings.Contains(out, "conn L2TP-IPSec") {
		t.Fatalf("missing L2TP inbound must render no L2TP conn in the multi path:\n%s", out)
	}
}

func TestRenderIPSecSecretsMultiPerInboundPSK(t *testing.T) {
	users := []model.L2TPUser{
		{Name: "alice", Password: "pw-one"},
		{Name: "bob", Password: "pw-two"},
	}
	a := RenderIPSecSecretsMulti("psk-aaa", users)
	b := RenderIPSecSecretsMulti("psk-bbb", users)
	if a == b {
		t.Fatal("changing the per-inbound PSK must change the render")
	}
	if !strings.Contains(a, `%any %any : PSK "psk-aaa"`) || !strings.Contains(b, `%any %any : PSK "psk-bbb"`) {
		t.Fatalf("PSK lines wrong:\n%s\n---\n%s", a, b)
	}
	// EAP lines are stable across PSK changes.
	for _, want := range []string{`alice : EAP "pw-one"`, `bob : EAP "pw-two"`} {
		if !strings.Contains(a, want) || !strings.Contains(b, want) {
			t.Fatalf("EAP line %q must be stable:\n%s\n---\n%s", want, a, b)
		}
	}
}

func TestGenerateIKEv2MobileConfig(t *testing.T) {
	der := []byte{0x30, 0x82, 0x01, 0x00, 0xde, 0xad, 0xbe, 0xef}
	conf := GenerateIKEv2MobileConfig("vpn.example.com", "vpn.example.com", "alice", "pw-one", der)
	for _, want := range []string{
		"com.apple.vpn.managed",
		"<string>IKEv2</string>",
		"<string>vpn.example.com</string>",
		"<string>alice</string>",
		"<string>pw-one</string>",
		"<key>RemoteAddress</key>",
		"<key>RemoteIdentifier</key>",
		"<key>LocalIdentifier</key>",
		"<key>AuthenticationMethod</key>",
		"<string>None</string>",
		"<key>ExtendedAuthEnabled</key>",
		"<key>AuthName</key>",
		"<key>AuthPassword</key>",
		"<key>DeadPeerDetectionRate</key>",
		"<string>Medium</string>",
		"<key>DisableMOBIKE</key>",
		"<key>IKESecurityAssociationParameters</key>",
		"<key>ChildSecurityAssociationParameters</key>",
		"<string>AES-256</string>",
		"<string>SHA2-256</string>",
		"<integer>14</integer>",
		// Trust-anchor payload (keyless self-signed server cert) with
		// the base64 DER.
		"<string>com.apple.security.root</string>",
		"<data>" + base64.StdEncoding.EncodeToString(der) + "</data>",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("IKEv2 mobileconfig missing %q:\n%s", want, conf)
		}
	}
	// The non-spec key ExtendedAuthIsEnabled is ignored by iOS, which
	// then defaults the profile to SharedSecret and demands a shared
	// secret at install time — it must never be emitted again.
	if strings.Contains(conf, "ExtendedAuthIsEnabled") {
		t.Fatalf("IKEv2 mobileconfig must not contain the non-spec ExtendedAuthIsEnabled key:\n%s", conf)
	}
	// Without a cert there is no trust-anchor payload.
	bare := GenerateIKEv2MobileConfig("vpn.example.com", "vpn.example.com", "alice", "pw-one", nil)
	if strings.Contains(bare, "com.apple.security.root") {
		t.Fatal("cert payload must be omitted when no DER is supplied")
	}
	// OverridePrimary is an L2TP-only profile key (fixed13 class C): the
	// IKEv2 mobileconfig must NOT carry it.
	if strings.Contains(conf, "OverridePrimary") || strings.Contains(bare, "OverridePrimary") {
		t.Fatal("IKEv2 mobileconfig must not contain OverridePrimary")
	}
}

func TestGenerateSSwanProfile(t *testing.T) {
	der := []byte{0x30, 0x82, 0x02, 0x00, 0x01, 0x02, 0x03}
	out := GenerateSSwanProfile("NOVA IKEv2", "vpn.example.com", "alice", "pw-one", der)
	var prof struct {
		UUID   string `json:"uuid"`
		Name   string `json:"name"`
		Type   string `json:"type"`
		Remote struct {
			Addr string `json:"addr"`
			Cert string `json:"cert"`
		} `json:"remote"`
		Local struct {
			EAP struct {
				User     string `json:"user"`
				Password string `json:"password"`
			} `json:"eap"`
		} `json:"local"`
	}
	if err := json.Unmarshal([]byte(out), &prof); err != nil {
		t.Fatalf("sswan profile must be valid JSON: %v\n%s", err, out)
	}
	if prof.UUID == "" || prof.Name != "NOVA IKEv2" || prof.Type != "ikev2-eap" {
		t.Fatalf("profile header wrong: %+v", prof)
	}
	if prof.Remote.Addr != "vpn.example.com" ||
		prof.Remote.Cert != base64.StdEncoding.EncodeToString(der) {
		t.Fatalf("remote wrong: %+v", prof.Remote)
	}
	if prof.Local.EAP.User != "alice" || prof.Local.EAP.Password != "pw-one" {
		t.Fatalf("local eap wrong: %+v", prof.Local.EAP)
	}
}

func TestGenerateIKEv2PowerShell(t *testing.T) {
	certB64 := base64.StdEncoding.EncodeToString([]byte{0x30, 0x01, 0x02})
	out := GenerateIKEv2PowerShell("NOVA IKEv2", "vpn.example.com", certB64)
	for _, want := range []string{
		"[Convert]::FromBase64String(\"" + certB64 + "\")",
		"Import-Certificate",
		`Cert:\LocalMachine\Root`,
		"Add-VpnConnection",
		"-TunnelType Ikev2",
		"-AuthenticationMethod Eap",
		"EapConfigXmlStream",
		"MsChapV2",
		"-EncryptionLevel Maximum",
		"-RememberCredential",
		"Set-VpnConnectionIPsecConfiguration",
		"Group14",
		"SHA256",
		`"vpn.example.com"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("IKEv2 PowerShell missing %q:\n%s", want, out)
		}
	}
}

func TestGenerateL2TPPowerShell(t *testing.T) {
	out := GenerateL2TPPowerShell("NOVA L2TP", "vpn.example.com", "inbound-psk")
	for _, want := range []string{
		"Add-VpnConnection",
		"-TunnelType L2tp",
		"-L2tpPsk 'inbound-psk'",
		"-AuthenticationMethod MsChapV2",
		"-EncryptionLevel Required",
		"-RememberCredential",
		`HKLM:\SYSTEM\CurrentControlSet\Services\PolicyAgent`,
		"AssumeUDPEncapsulationContextOnSendRule",
		"-Value 2",
		"DWord",
		"PolicyAgent",
		"RasMan",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("L2TP PowerShell missing %q:\n%s", want, out)
		}
	}
}

func TestParseIPSecStatusAll(t *testing.T) {
	fixture := `Security Associations (2 up, 0 connecting):
IKEv2-EAP[3]: ESTABLISHED 12 minutes ago, 45.38.228.4[45.38.228.4]...85.10.20.30[192.168.1.5]
IKEv2-EAP[3]: Remote EAP identity: alice
IKEv2-EAP[3]: CHILD_SA IKEv2-EAP{1} established with SPIs c0ffee01_i c0ffee02_o and TS 0.0.0.0/0 === 10.10.0.2/32
        IKEv2-EAP{1}:  AES_CBC_256/HMAC_SHA2_256_128, 123456 bytes_i (800 pkts, 5s ago), 654321 bytes_o (900 pkts, 5s ago), rekeying disabled
        IKEv2-EAP{1}:  0.0.0.0/0 === 10.10.0.2/32
IKEv2-eu-west[7]: ESTABLISHED 2 minutes ago, 45.38.228.4[eu.example.com]...91.20.30.40[10.0.0.8]
IKEv2-eu-west[7]: CHILD_SA IKEv2-eu-west{4} established with SPIs abcd0001_i abcd0002_o and TS 0.0.0.0/0 === 10.10.0.3/32
        IKEv2-eu-west{4}:  AES_CBC_256/HMAC_SHA2_256_128, 2048 bytes_i (16 pkts, 1s ago), 4096 bytes_o (32 pkts, 1s ago), rekeying disabled
`
	sessions := ParseIPSecStatusAll(fixture)
	if len(sessions) != 2 {
		t.Fatalf("expected 2 sessions, got %d: %+v", len(sessions), sessions)
	}
	alice := sessions[0]
	if alice.ConnName != "IKEv2-EAP" || alice.UniqueId != "3" || alice.Identity != "alice" {
		t.Fatalf("first SA parsed wrong: %+v", alice)
	}
	if alice.BytesIn != 123456 || alice.BytesOut != 654321 {
		t.Fatalf("first SA counters wrong: %+v", alice)
	}
	anon := sessions[1]
	if anon.ConnName != "IKEv2-eu-west" || anon.UniqueId != "7" || anon.Identity != "" {
		t.Fatalf("second SA (no EAP identity) parsed wrong: %+v", anon)
	}
	if anon.BytesIn != 2048 || anon.BytesOut != 4096 {
		t.Fatalf("second SA counters wrong: %+v", anon)
	}
	if got := ParseIPSecStatusAll(""); len(got) != 0 {
		t.Fatalf("empty output must parse to zero sessions, got %v", got)
	}
}

// TestParseIPSecStatusAllRealTurkeyOutput feeds the parser a verbatim
// `ipsec statusall` capture from a production host (strongSwan 5.9.13,
// 2026-12-06). Real statusall has NO "Remote EAP identity:" line — the
// EAP identity appears only in the SA header, as the bracketed ID of the
// remote endpoint: `10.10.1.1[85.9.106.174]...10.10.1.2[uja91acyy0]`.
// Regression test: the parser used to return Identity="" for this shape,
// so syncIKEv2Sessions skipped every live IKEv2 SA and no IKEv2 traffic
// ever landed in user counters.
func TestParseIPSecStatusAllRealTurkeyOutput(t *testing.T) {
	fixture := `Connections:
  L2TP-IPSec:  %any...%any  IKEv1, dpddelay=30s
  L2TP-IPSec:   local:  uses pre-shared key authentication
  L2TP-IPSec:   remote: uses pre-shared key authentication
  L2TP-IPSec:   child:  dynamic[udp/l2f] === dynamic[udp] TRANSPORT, dpdaction=none
   IKEv2-EAP:  %any...%any  IKEv2, dpddelay=30s
   IKEv2-EAP:   local:  [85.9.106.174] uses public key authentication
   IKEv2-EAP:   cert:  "CN=85.9.106.174"
   IKEv2-EAP:   remote: uses EAP_MSCHAPV2 authentication
   IKEv2-EAP:   child:  0.0.0.0/0 === dynamic TUNNEL, dpdaction=none
Security Associations (1 up, 0 connecting):
   IKEv2-EAP[6]: ESTABLISHED 3 minutes ago, 10.10.1.1[85.9.106.174]...10.10.1.2[uja91acyy0]
   IKEv2-EAP[6]: IKEv2 SPIs: cfbebc4676a1de7f_i ac61fb15606f6be0_r*, public key reauthentication in 2 hours
   IKEv2-EAP[6]: IKE proposal: AES_CBC_256/HMAC_SHA2_256_128/PRF_HMAC_SHA2_256/MODP_2048
   IKEv2-EAP{5}:  INSTALLED, TUNNEL, reqid 1, ESP in UDP SPIs: ccc8f4df_i 01ed8bee_o
   IKEv2-EAP{5}:  AES_CBC_256/HMAC_SHA2_256_128, 398493 bytes_i (1957 pkts, 1s ago), 1725065 bytes_o (2215 pkts, 1s ago), rekeying in 39 minutes
   IKEv2-EAP{5}:   0.0.0.0/0 === 10.12.0.2/32
`
	sessions := ParseIPSecStatusAll(fixture)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d: %+v", len(sessions), sessions)
	}
	s := sessions[0]
	if s.ConnName != "IKEv2-EAP" || s.UniqueId != "6" {
		t.Fatalf("SA parsed wrong: %+v", s)
	}
	if s.Identity != "uja91acyy0" {
		t.Fatalf("expected EAP identity uja91acyy0 from SA header, got %q", s.Identity)
	}
	if s.BytesIn != 398493 || s.BytesOut != 1725065 {
		t.Fatalf("counters wrong: %+v", s)
	}
}

func TestExcludeIPv4(t *testing.T) {
	// Edge cases: the excluded address at either end of the space.
	for _, tc := range []struct {
		ip    string
		first string
		last  string
	}{
		{"0.0.0.0", "0.0.0.1/32", "128.0.0.0/1"},
		{"255.255.255.255", "0.0.0.0/1", "255.255.255.254/32"},
	} {
		got := excludeIPv4(netip.MustParseAddr(tc.ip))
		if len(got) != 32 {
			t.Fatalf("excludeIPv4(%s) = %d prefixes, want 32: %v", tc.ip, len(got), got)
		}
		if got[0] != tc.first || got[len(got)-1] != tc.last {
			t.Fatalf("excludeIPv4(%s) = [%s ... %s], want [%s ... %s]", tc.ip, got[0], got[len(got)-1], tc.first, tc.last)
		}
	}
	// The live entry host: every address except it is covered exactly
	// once, and the entry host itself is in no prefix.
	ip := netip.MustParseAddr("85.9.106.174")
	got := excludeIPv4(ip)
	if len(got) < 2 || len(got) > 32 {
		t.Fatalf("excludeIPv4(85.9.106.174) = %d prefixes, want 2..32", len(got))
	}
	prefixes := make([]netip.Prefix, 0, len(got))
	for _, s := range got {
		p, err := netip.ParsePrefix(s)
		if err != nil || !p.IsValid() || !p.Addr().Is4() {
			t.Fatalf("excludeIPv4 produced invalid prefix %q: %v", s, err)
		}
		if p.Contains(ip) {
			t.Fatalf("exclusion still contains the entry host: %s", s)
		}
		prefixes = append(prefixes, p)
	}
	for i := 0; i < len(prefixes); i++ {
		for j := i + 1; j < len(prefixes); j++ {
			if prefixes[i].Overlaps(prefixes[j]) {
				t.Fatalf("exclusion prefixes overlap: %s vs %s", prefixes[i], prefixes[j])
			}
		}
	}
	for _, addr := range []string{"0.0.0.0", "85.9.106.173", "85.9.106.175", "255.255.255.255"} {
		a := netip.MustParseAddr(addr)
		covered := 0
		for _, p := range prefixes {
			if p.Contains(a) {
				covered++
			}
		}
		if covered != 1 {
			t.Fatalf("address %s covered %d times, want exactly 1", addr, covered)
		}
	}
}

// D4: the IKEv2 CHILD must not capture the entry host itself, or a
// live L2TP session dies the moment the CHILD comes up.
func TestRenderIPSecConfMultiEntryIPExclusion(t *testing.T) {
	ikev2 := []model.VpnInbound{
		{Id: 1, Kind: model.VpnInboundKindIKEv2, Name: "ikev2", IsDefault: true, Enable: true, RemoteHost: "203.0.113.7"},
		{Id: 2, Kind: model.VpnInboundKindIKEv2, Name: "named", Enable: true, RemoteHost: "eu.example.com"},
	}
	l2tp := &model.VpnInbound{Id: 3, Kind: model.VpnInboundKindL2TP, Name: "l2tp", IsDefault: true, Enable: true, RemoteHost: "198.51.100.9"}
	out := RenderIPSecConfMulti(ikev2, l2tp, "203.0.113.7")

	// The IP entry host is excluded from the tunnel selectors: no
	// 0.0.0.0/0 leftsubnet anywhere near its conn, and no listed CIDR
	// contains it.
	lines := strings.Split(out, "\n")
	subnets := []string{}
	for _, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "leftsubnet=") {
			subnets = append(subnets, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "leftsubnet=")))
		}
	}
	if len(subnets) != 2 {
		t.Fatalf("expected 2 leftsubnet lines, got %d:\n%s", len(subnets), out)
	}
	ip := netip.MustParseAddr("203.0.113.7")
	found := false
	for _, s := range subnets {
		if s == "0.0.0.0/0" {
			continue // the hostname inbound keeps the full tunnel
		}
		found = true
		for _, cidr := range strings.Split(s, ",") {
			p, err := netip.ParsePrefix(cidr)
			if err != nil {
				t.Fatalf("invalid CIDR %q in leftsubnet: %v", cidr, err)
			}
			if p.Contains(ip) {
				t.Fatalf("leftsubnet still covers the entry host: %s", cidr)
			}
		}
	}
	if !found {
		t.Fatalf("no excluded leftsubnet rendered:\n%s", out)
	}
	// The L2TP conn pins the responder identity to the entry host —
	// the L2TP inbound's own RemoteHost wins over the module host
	// (the server's own IP, which no client dials).
	if n := strings.Count(out, "leftid=198.51.100.9"); n != 1 {
		t.Fatalf("expected leftid=198.51.100.9 once (L2TP conn), got %d:\n%s", n, out)
	}
	if n := strings.Count(out, "leftid=203.0.113.7"); n != 1 {
		t.Fatalf("expected leftid=203.0.113.7 once (default IKEv2 conn), got %d:\n%s", n, out)
	}
	if !strings.Contains(out, "leftsubnet=0.0.0.0/0") {
		t.Fatalf("hostname inbound must keep leftsubnet=0.0.0.0/0:\n%s", out)
	}
}

func TestIKEv2ConnectingDoesNotBlockEstablishedTraffic(t *testing.T) {
	const active = "IKEv2-EAP[8]: ESTABLISHED 5s ago, 192.0.2.1[gw]...192.0.2.2[fixture]\nIKEv2-EAP{3}: 128 bytes_i, 256 bytes_o\n"
	const pending = "IKEv2-EAP[9]: CONNECTING, 192.0.2.1[gw]...192.0.2.3[peer]\nIKEv2-EAP[9]: IKEv2 SPIs: pending\n"
	const summary = "Security Associations (1 up, 1 connecting):\n"
	for _, output := range []string{summary + active + pending, summary + pending + active, "Security Associations (0 up, 1 connecting):\n" + pending} {
		rows := ParseIPSecStatusAll(output)
		if strings.Contains(output, "ESTABLISHED") {
			if len(rows) != 1 || rows[0].UniqueId != "8" || rows[0].Identity != "fixture" || rows[0].BytesIn != 128 || rows[0].BytesOut != 256 {
				t.Fatalf("incorrect established counters: %+v", rows)
			}
		} else if len(rows) != 0 {
			t.Fatal("pending SA became an online session")
		}
		if !completeIPSecSnapshot(output, rows) {
			t.Fatal("negotiating SA blocked an otherwise complete poll")
		}
	}
	for _, output := range []string{summary + active, summary + pending, summary + pending + strings.Replace(active, ", 256 bytes_o", "", 1), summary + active + strings.Replace(pending, "CONNECTING", "UNKNOWN", 1)} {
		if completeIPSecSnapshot(output, ParseIPSecStatusAll(output)) {
			t.Fatal("accepted inconsistent or truncated output")
		}
	}
}
