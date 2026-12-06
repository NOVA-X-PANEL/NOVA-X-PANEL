package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// H1 regression: certificate revocation must be real. The daemons only
// enforce the easy-rsa index when their rendered config carries
// crl-verify AND the CRL file is regenerated after each revoke.

func TestRenderOpenVPNServerConfigCRLVerify(t *testing.T) {
	ib := testOvpnInbound()
	want := "crl-verify " + openVPNCrlPath

	// cert + certpass verify client certificates: both must check the CRL.
	for _, mode := range []string{"cert", "certpass"} {
		conf := RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: mode})
		if !strings.Contains(conf, want) {
			t.Fatalf("%s config must contain %q:\n%s", mode, want, conf)
		}
	}

	// fixed13 flip: userpass now renders verify-client-cert optional,
	// so presented certificates ARE verified — it must check the CRL
	// too, or a revoked certificate would keep authenticating as a
	// certificate-only user. (Pre-fixed13 it rendered
	// verify-client-cert none and had no crl-verify.)
	conf := RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: "userpass"})
	if !strings.Contains(conf, want) {
		t.Fatalf("userpass config must contain %q:\n%s", want, conf)
	}
}

func TestFilterOpenVPNExtraDirectivesCRLVerify(t *testing.T) {
	// crl-verify is panel-emitted but must NOT be on the blocklist: an
	// owner may override the CRL path via extra directives (appended
	// last, they win). Genuinely dangerous directives stay blocked.
	clean, rejected := FilterOpenVPNExtraDirectives("crl-verify /etc/openvpn/custom-crl.pem\nca /tmp/evil-ca.crt\n")
	if !strings.Contains(clean, "crl-verify /etc/openvpn/custom-crl.pem") {
		t.Fatalf("crl-verify extra directive must pass the filter, got clean=%q rejected=%v", clean, rejected)
	}
	if strings.Contains(clean, "evil-ca") {
		t.Fatalf("ca directive must stay blocked, got clean=%q", clean)
	}
	foundCA := false
	for _, r := range rejected {
		if strings.HasPrefix(r, "ca ") {
			foundCA = true
		}
		if strings.HasPrefix(r, "crl-verify") {
			t.Fatalf("crl-verify must not be reported rejected: %v", rejected)
		}
	}
	if !foundCA {
		t.Fatalf("expected the ca line in rejected, got %v", rejected)
	}
}

func TestOpenVPNGenCRLScript(t *testing.T) {
	script := openVPNGenCRLScript()
	for _, want := range []string{
		"./easyrsa --batch gen-crl",                 // actually generates the CRL from the index
		"pki/index.txt",                             // scaffolds a pre-CRL deployment's index
		"pki/crlnumber",                             // ... and its CRL number file
		"pki/ca.crt",                                // CA material is synced into the PKI
		"cp -f " + defaultEasyRsaDir + "/pki/crl.pem " + openVPNCrlPath, // publishes where the daemons read it
		"chmod 644 " + openVPNCrlPath,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("gen-crl script missing %q:\n%s", want, script)
		}
	}
	if openVPNCrlPath != "/etc/openvpn/server/crl.pem" {
		t.Fatalf("CRL path drifted: %q", openVPNCrlPath)
	}
}

func TestEnsureOpenVPNCRLDirective(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "server.conf")
	original := "port 1194\nproto tcp\nca /etc/openvpn/server/ca.crt\n"
	if err := os.WriteFile(conf, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ensureOpenVPNCRLDirective(conf); err != nil {
		t.Fatalf("ensure directive: %v", err)
	}
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "crl-verify "+openVPNCrlPath) {
		t.Fatalf("directive not added:\n%s", data)
	}
	// Idempotent: a second pass must not duplicate the line.
	if err := ensureOpenVPNCRLDirective(conf); err != nil {
		t.Fatalf("ensure directive (2nd): %v", err)
	}
	data, _ = os.ReadFile(conf)
	if n := strings.Count(string(data), "crl-verify"); n != 1 {
		t.Fatalf("expected exactly one crl-verify line, got %d:\n%s", n, data)
	}
	// Missing file: no daemon to converge, not an error.
	if err := ensureOpenVPNCRLDirective(filepath.Join(dir, "absent.conf")); err != nil {
		t.Fatalf("missing conf must not error: %v", err)
	}
}
