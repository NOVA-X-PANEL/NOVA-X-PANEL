package service

import (
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func testOvpnInbound() *model.VpnInbound {
	return &model.VpnInbound{
		Id: 7, Kind: model.VpnInboundKindOpenVPN, Name: "eu-west",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
	}
}

func TestRenderOpenVPNServerConfigAuthModes(t *testing.T) {
	ib := testOvpnInbound()

	// userpass: auth stack + verify-client-cert optional +
	// auth-user-pass-optional (fixed13: presented certificates are
	// verified so certificate-only users can sign in, while
	// username+password users keep theirs; the legacy rendering used
	// verify-client-cert none).
	conf := RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: "userpass"})
	for _, want := range []string{
		"port 1196", "proto udp", "dev tun",
		"server 10.9.0.0 255.255.255.0",
		"push \"dhcp-option DNS 1.1.1.1\"",
		"management 127.0.0.1 7607",
		"client-config-dir /etc/openvpn/ccd-eu-west",
		"status /var/log/openvpn/openvpn-status-eu-west.log 10",
		"log-append /var/log/openvpn/openvpn-eu-west.log",
		"cert /etc/openvpn/server/eu-west.crt",
		"script-security 2",
		"auth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file",
		"client-connect /usr/local/x-ui/bin/openvpn-auth.py",
		"client-disconnect /usr/local/x-ui/bin/openvpn-auth.py",
		"verify-client-cert optional",
		"auth-user-pass-optional",
		"crl-verify /etc/openvpn/server/crl.pem",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("userpass config missing %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "verify-client-cert none") {
		t.Fatalf("userpass config must not contain verify-client-cert none:\n%s", conf)
	}
	if strings.Contains(conf, "username-as-common-name") {
		t.Fatalf("userpass config must not contain username-as-common-name (it empties the common_name of certificate-only sessions):\n%s", conf)
	}
	if strings.Contains(conf, "tls-crypt") {
		t.Fatalf("userpass config must not contain tls-crypt when disabled:\n%s", conf)
	}

	// certpass: hooks present, but no verify-client-cert none.
	conf = RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: "certpass"})
	if !strings.Contains(conf, "auth-user-pass-verify") || !strings.Contains(conf, "client-connect") {
		t.Fatalf("certpass config must include auth hooks:\n%s", conf)
	}
	if strings.Contains(conf, "verify-client-cert none") || strings.Contains(conf, "username-as-common-name") {
		t.Fatalf("certpass config must not relax client-cert verification:\n%s", conf)
	}

	// cert: no auth hooks at all.
	conf = RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: "cert"})
	for _, banned := range []string{
		"auth-user-pass-verify", "client-connect", "client-disconnect",
		"script-security", "verify-client-cert", "username-as-common-name",
	} {
		if strings.Contains(conf, banned) {
			t.Fatalf("cert config must not contain %q:\n%s", banned, conf)
		}
	}
}

func TestRenderOpenVPNServerConfigTlsCryptAndExtraDirectives(t *testing.T) {
	ib := testOvpnInbound()
	conf := RenderOpenVPNServerConfig(ib, OvpnInboundSettings{
		AuthMode: "certpass",
		TlsCrypt: true,
		ExtraDirectives: "cipher AES-256-GCM\n" +
			"push \"route 10.0.0.0 255.0.0.0\"\n" +
			"script-security 3\n" +
			"plugin /tmp/evil.so\n" +
			"# a comment\n",
	})
	if !strings.Contains(conf, "tls-crypt /etc/openvpn/server/eu-west-tls.key") {
		t.Fatalf("tls-crypt line missing:\n%s", conf)
	}
	if !strings.Contains(conf, "cipher AES-256-GCM") {
		t.Fatalf("harmless extra directive must be appended:\n%s", conf)
	}
	for _, banned := range []string{"push \"route", "script-security 3", "plugin /tmp/evil.so"} {
		if strings.Contains(conf, banned) {
			t.Fatalf("blocked extra directive %q leaked into config:\n%s", banned, conf)
		}
	}
	// Extra directives come last (the managed section also sets a
	// cipher, so compare against the LAST cipher occurrence).
	if strings.LastIndex(conf, "cipher AES-256-GCM") < strings.Index(conf, "tls-crypt") {
		t.Fatalf("extra directives must be appended after managed directives:\n%s", conf)
	}
}

func TestFilterOpenVPNExtraDirectives(t *testing.T) {
	clean, rejected := FilterOpenVPNExtraDirectives(
		"cipher AES-256-GCM\n" +
			"# comment\n" +
			"\n" +
			"push \"dhcp-option DNS 9.9.9.9\"\n" +
			"script-security 2\n" +
			"management 127.0.0.1 9999\n" +
			"keepalive 10 120\n" +
			"tls-auth /etc/openvpn/ta.key\n")
	if !strings.Contains(clean, "cipher AES-256-GCM") || !strings.Contains(clean, "keepalive 10 120") {
		t.Fatalf("harmless directives must pass through, got %q", clean)
	}
	if !strings.Contains(clean, "# comment") {
		t.Fatalf("comments must pass through, got %q", clean)
	}
	for _, banned := range []string{"push", "script-security", "management", "tls-auth"} {
		if strings.Contains(clean, banned) {
			t.Fatalf("blocked directive %q leaked into clean output %q", banned, clean)
		}
	}
	if len(rejected) != 4 {
		t.Fatalf("expected 4 rejected directives, got %v", rejected)
	}
	joined := strings.Join(rejected, "|")
	for _, want := range []string{"push", "script-security", "management", "tls-auth"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("rejected list must report %q, got %v", want, rejected)
		}
	}
}

func TestValidateOpenVPNStaticIp(t *testing.T) {
	subnet := "10.9.0.0/24"
	// Top quarter of a /24 host range is .192–.254.
	if err := ValidateOpenVPNStaticIp("10.9.0.200", subnet); err != nil {
		t.Fatalf("top-quarter address must be accepted: %v", err)
	}
	if err := ValidateOpenVPNStaticIp("10.9.0.254", subnet); err != nil {
		t.Fatalf("last usable host must be accepted: %v", err)
	}
	for _, bad := range []string{
		"10.9.0.10",  // lower quarter
		"10.9.0.100", // middle of the range
		"10.9.1.200", // out of subnet
		"10.9.0.1",   // server address
		"10.9.0.0",   // network address
		"10.9.0.255", // broadcast
		"not-an-ip",
	} {
		if err := ValidateOpenVPNStaticIp(bad, subnet); err == nil {
			t.Fatalf("address %s must be rejected for %s", bad, subnet)
		}
	}
	if err := ValidateOpenVPNStaticIp("10.9.0.200", "bogus"); err == nil {
		t.Fatal("invalid subnet must be rejected")
	}
}

func TestMergeOpenVPNRemotes(t *testing.T) {
	base := "client\ndev tun\nproto tcp\nremote 1.2.3.4 1194\nverb 3\n<ca>\nCA\n</ca>\n<cert>\nCERT\n</cert>\n"
	merged := MergeOpenVPNRemotes(base, []string{"5.6.7.8 1196 udp", "remote 9.10.11.12 443 tcp"})
	if !strings.Contains(merged, "remote 5.6.7.8 1196 udp\n") {
		t.Fatalf("triple must be normalised to a remote line:\n%s", merged)
	}
	if !strings.Contains(merged, "remote 9.10.11.12 443 tcp\n") {
		t.Fatalf("full remote line must be kept:\n%s", merged)
	}
	// Remotes are inserted before <ca>, base otherwise untouched.
	caIdx := strings.Index(merged, "<ca>")
	if strings.Index(merged, "remote 5.6.7.8") > caIdx || strings.Index(merged, "remote 9.10.11.12") > caIdx {
		t.Fatalf("remotes must be inserted before <ca>:\n%s", merged)
	}
	restored := strings.Replace(merged, "remote 5.6.7.8 1196 udp\nremote 9.10.11.12 443 tcp\n", "", 1)
	if restored != base {
		t.Fatalf("base profile must be untouched apart from inserted remotes:\n%q\nwant:\n%q", restored, base)
	}
	// No <ca>: remotes go at the end; empty extras are a no-op.
	noCa := MergeOpenVPNRemotes("client\nremote 1.2.3.4 1194\n", []string{"5.6.7.8 1196 udp"})
	if !strings.HasSuffix(noCa, "remote 5.6.7.8 1196 udp\n") {
		t.Fatalf("remotes must be appended when no <ca> block exists:\n%s", noCa)
	}
	if got := MergeOpenVPNRemotes(base, nil); got != base {
		t.Fatal("empty extra list must return the base profile unchanged")
	}
}

func TestParseOvpnInboundSettingsDefaults(t *testing.T) {
	if st := ParseOvpnInboundSettings(nil); st.AuthMode != "userpass" {
		t.Fatalf("nil inbound must default to userpass, got %q", st.AuthMode)
	}
	ib := &model.VpnInbound{Settings: `{"authMode":"bogus"}`}
	if st := ParseOvpnInboundSettings(ib); st.AuthMode != "userpass" {
		t.Fatalf("unknown authMode must default to userpass, got %q", st.AuthMode)
	}
	ib.Settings = `{"authMode":"cert","tlsCrypt":true,"extraDirectives":"cipher AES-128-GCM"}`
	st := ParseOvpnInboundSettings(ib)
	if st.AuthMode != "cert" || !st.TlsCrypt || st.ExtraDirectives == "" {
		t.Fatalf("settings not parsed: %+v", st)
	}
}

func TestNormalizeInboundIdsInput(t *testing.T) {
	for raw, want := range map[string]string{
		"":      "",
		"[1,2]": "[1,2]",
		"1,2":   "[1,2]",
		"2, 1":  "[1,2]",
		"3":     "[3]",
	} {
		got, err := NormalizeInboundIdsInput(raw)
		if err != nil || got != want {
			t.Fatalf("NormalizeInboundIdsInput(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := NormalizeInboundIdsInput("1,x"); err == nil {
		t.Fatal("non-numeric comma list must be rejected")
	}
}

func TestOvpnInboundRuntimeMapping(t *testing.T) {
	def := &model.VpnInbound{Id: 1, Kind: model.VpnInboundKindOpenVPN, Name: "server", IsDefault: true}
	rt := ovpnInboundRuntime(def)
	if rt.ConfPath != "/etc/openvpn/server/server.conf" || rt.Unit != "openvpn-server@server" || rt.MgmtPort != 7505 {
		t.Fatalf("default inbound must keep the legacy layout, got %+v", rt)
	}
	ib := testOvpnInbound()
	rt = ovpnInboundRuntime(ib)
	if rt.ConfPath != "/etc/openvpn/server/eu-west.conf" ||
		rt.CcdDir != "/etc/openvpn/ccd-eu-west" ||
		rt.MgmtAddr != "127.0.0.1:7607" ||
		rt.Unit != "openvpn-server@eu-west" {
		t.Fatalf("non-default runtime mapping wrong: %+v", rt)
	}
}
