package service

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// D1: RSA lines for default + named inbound keys.
func TestClassD1SecretsRSAKeys(t *testing.T) {
	inbounds := []model.VpnInbound{
		{Kind: model.VpnInboundKindIKEv2, Name: "ikev2", IsDefault: true},
		{Kind: model.VpnInboundKindIKEv2, Name: "eu-west"},
	}
	out := RenderIPSecSecretsMultiForInbounds("psk", []model.L2TPUser{{Name: "alice", Password: "pw"}}, inbounds)
	for _, want := range []string{": RSA " + l2tpServerKeyPath, ": RSA /etc/ipsec.d/private/eu-west-key.pem", `alice : EAP "pw"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	if def := RenderIPSecSecrets("psk", nil); !strings.Contains(def, ": RSA "+l2tpServerKeyPath) {
		t.Fatalf("legacy renderer must carry default RSA line:\n%s", def)
	}
}

// D2+D6: rightsourceip per inbound / module fallback; no eap_identity.
// The module subnet is the L2TP pool, so it is NEVER an IKEv2 pool
// (finding B): an inbound without its own Subnet gets the dedicated
// IKEv2 default 10.13.0.0/24, and an explicit Subnet overlapping the
// L2TP pool is moved to the default too.
func TestClassD2RightSourceIP(t *testing.T) {
	ikev2 := []model.VpnInbound{
		{Kind: model.VpnInboundKindIKEv2, Name: "ikev2", IsDefault: true, Subnet: "10.20.0.0/24"},
		{Kind: model.VpnInboundKindIKEv2, Name: "eu-west", RemoteHost: "eu.example.com"},
		{Kind: model.VpnInboundKindIKEv2, Name: "clash", Subnet: "10.99.0.0/24"},
	}
	out := RenderIPSecConfMultiWithPool(ikev2, nil, "vpn.example.com", "10.99.0.0/24")
	if !strings.Contains(out, "rightsourceip=10.20.0.0/24") {
		t.Fatalf("inbound pool missing:\n%s", out)
	}
	if !strings.Contains(out, "rightsourceip=10.13.0.0/24") {
		t.Fatalf("default IKEv2 pool missing:\n%s", out)
	}
	if strings.Contains(out, "rightsourceip=10.99.0.0/24") {
		t.Fatalf("module subnet must never be an IKEv2 pool (finding B):\n%s", out)
	}
	if strings.Contains(out, "eap_identity") {
		t.Fatalf("eap_identity must not be rendered (D6):\n%s", out)
	}
	if n := strings.Count(out, "rightsourceip="); n != 3 {
		t.Fatalf("expected 3 rightsourceip lines (IKEv2 only, not L2TP), got %d:\n%s", n, out)
	}
}

// D3: verify decision + fallback exercised when systemctl is a no-op +
// error surfaces when both paths fail. This proves the decision/fallback
// wiring with fake process states; it does not prove real daemon
// behaviour on a live host.
func TestClassD3RestartVerification(t *testing.T) {
	if !daemonRestartVerified(daemonProcState{}, daemonProcState{PID: 10, StartTime: 5, Found: true}) {
		t.Fatal("fresh start must verify")
	}
	if daemonRestartVerified(daemonProcState{PID: 10, StartTime: 5, Found: true}, daemonProcState{PID: 10, StartTime: 5, Found: true}) {
		t.Fatal("same pid+starttime must NOT verify")
	}
	if !daemonRestartVerified(daemonProcState{PID: 10, StartTime: 5, Found: true}, daemonProcState{PID: 10, StartTime: 9, Found: true}) {
		t.Fatal("same pid, new starttime must verify")
	}
	// Stub systemctl no-op: state only changes on directRestart.
	state := map[string]daemonProcState{}
	directCalls := 0
	deps := daemonRestartDeps{
		snapshot: func(spec daemonSpec) daemonProcState {
			if st, ok := state[spec.label]; ok {
				return st
			}
			return daemonProcState{PID: 100, StartTime: 1, Found: true}
		},
		systemctlRestart: func(string) error { return nil }, // no-op success, like dead dbus
		directRestart: func(spec daemonSpec) error {
			directCalls++
			state[spec.label] = daemonProcState{PID: 200, StartTime: 2, Found: true}
			return nil
		},
	}
	if err := restartDaemonsWith(deps); err != nil {
		t.Fatalf("fallback should succeed: %v", err)
	}
	if directCalls != len(ipsecDaemonSpecs) {
		t.Fatalf("direct fallback must run per daemon, got %d", directCalls)
	}
	// Both paths fail to change state -> real error.
	deps.directRestart = func(spec daemonSpec) error { return nil }
	delete(state, "strongSwan")
	delete(state, "xl2tpd")
	if err := restartDaemonsWith(deps); err == nil {
		t.Fatal("unverifiable restart must return an error")
	}
	// /proc stat parsing.
	st, err := parseProcStatStartTime("123 (charon) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 9999 20")
	if err != nil || st != 9999 {
		t.Fatalf("parseProcStatStartTime = %d, %v", st, err)
	}
}

// D4: effective subnet resolution.
func TestClassD4EffectiveSubnet(t *testing.T) {
	ib := &model.VpnInbound{Kind: model.VpnInboundKindL2TP, Subnet: "10.12.0.0/24"}
	if got := effectiveL2TPSubnet(ib, "10.10.0.0/24"); got != "10.12.0.0/24" {
		t.Fatalf("inbound subnet must win, got %s", got)
	}
	if got := effectiveL2TPSubnet(&model.VpnInbound{}, "10.10.0.0/24"); got != "10.10.0.0/24" {
		t.Fatalf("module fallback, got %s", got)
	}
	if got := effectiveL2TPSubnet(nil, ""); got != defaultL2TPSubnet {
		t.Fatalf("default fallback, got %s", got)
	}
	xl, err := RenderXl2tpdConf(effectiveL2TPSubnet(ib, "10.10.0.0/24"))
	if err != nil || !strings.Contains(xl, "ip range = 10.12.0.10-") {
		t.Fatalf("xl2tpd must use inbound subnet: %v\n%s", err, xl)
	}
}

// D5: cert mismatch detection for hostnames and IPs.
func TestClassD5CertMatchesHost(t *testing.T) {
	mk := func(cn string, dns []string, ips []net.IP) []byte {
		key, _ := rsa.GenerateKey(rand.Reader, 1024)
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn}, DNSNames: dns, IPAddresses: ips, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	old := mk("206.1.100.205", nil, []net.IP{net.ParseIP("206.1.100.205")})
	if !certMatchesHost(old, "206.1.100.205") {
		t.Fatal("matching IP cert must pass")
	}
	if certMatchesHost(old, "85.9.106.174") {
		t.Fatal("stale IP cert must be detected as mismatch (regenerate)")
	}
	dns := mk("vpn.example.com", []string{"vpn.example.com"}, nil)
	if !certMatchesHost(dns, "vpn.example.com") || certMatchesHost(dns, "other.example.com") {
		t.Fatal("DNS SAN matching wrong")
	}
	if certMatchesHost([]byte("not pem"), "vpn.example.com") {
		t.Fatal("unparseable cert must mismatch")
	}
}

// D7: guard script is exact and check-before-add idempotent in shape.
func TestClassD7GuardScript(t *testing.T) {
	s := l2tp1701GuardScript()
	for _, want := range []string{
		"iptables -C INPUT -p udp --dport 1701 -m policy --dir in --pol ipsec -j ACCEPT",
		"iptables -A INPUT -p udp --dport 1701 -m policy --dir in --pol ipsec -j ACCEPT",
		"iptables -C INPUT -p udp --dport 1701 -j DROP",
		"iptables -A INPUT -p udp --dport 1701 -j DROP",
		"netfilter-persistent save",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("guard script missing %q:\n%s", want, s)
		}
	}
	if s != l2tp1701GuardScript() {
		t.Fatal("guard script must be deterministic")
	}
	// ACCEPT (ipsec) must be applied before DROP.
	if strings.Index(s, "--pol ipsec -j ACCEPT") > strings.Index(s, "-j DROP") {
		t.Fatal("ipsec ACCEPT must precede cleartext DROP")
	}
}

// Cycle-2: missingIPSecConns parses the "Connections:" section of `ipsec
// statusall` (one "<name>: ..." header line per loaded conn) and
// reports the wanted conns that are absent; a CHILD line
// ("IKEv2-21{1}: ...") must not count as the conn itself.
func TestCycle2MissingIPSecConns(t *testing.T) {
	status := `Status of IKE charon daemon (strongSwan 5.9.13, Linux 6.8.0-151-generic, x86_64):
  uptime: 56 minutes, since Dec 07 15:07:13 2026
Connections:
  IKEv2-21:  206.1.100.205...%any  IKEv2
  IKEv2-21:   local:  [C=IR, O=NOVA] uses public key authentication
  IKEv2-21:   remote: [%any] uses EAP
  IKEv2-21{1}:  INSTALLED, TUNNEL, reqid 1, ESP in UDP SPIs: c1234_i 5678_o
  IKEv2-21{1}:  10.13.0.0/24 === 10.13.0.1/32
  L2TP-IPSec:  206.1.100.205...%any  IKEv1
Security Associations (1 up, 0 connecting):
  IKEv2-21[1]: ESTABLISHED 2 minutes ago
`
	want := map[string]bool{"IKEv2-21": true, "L2TP-IPSec": true, "IKEv2-99": true}
	missing := missingIPSecConns(status, want)
	if len(missing) != 1 || missing[0] != "IKEv2-99" {
		t.Fatalf("missing = %v, want [IKEv2-99]", missing)
	}
	if got := missingIPSecConns(status, map[string]bool{"IKEv2-21": true, "L2TP-IPSec": true}); len(got) != 0 {
		t.Fatalf("missing = %v, want none", got)
	}
	// Empty Connections section: everything is missing.
	empty := "Connections:\nSecurity Associations (0 up, 0 connecting):\n  none\n"
	if got := missingIPSecConns(empty, map[string]bool{"IKEv2-21": true}); len(got) != 1 {
		t.Fatalf("empty conns: missing = %v, want [IKEv2-21]", got)
	}
}

// Cycle-2: the charon-only restart touches exactly one spec — xl2tpd
// must not be bounced by an ipsec.conf change (its PPP sessions are
// unaffected by CHILD content).
func TestCycle2RestartStrongSwanOnly(t *testing.T) {
	state := map[string]daemonProcState{
		"strongSwan": {PID: 100, StartTime: 1, Found: true},
		"xl2tpd":     {PID: 300, StartTime: 3, Found: true},
	}
	restarted := map[string]bool{}
	deps := daemonRestartDeps{
		snapshot:         func(spec daemonSpec) daemonProcState { return state[spec.label] },
		systemctlRestart: func(string) error { return nil },
		directRestart: func(spec daemonSpec) error {
			restarted[spec.label] = true
			state[spec.label] = daemonProcState{PID: 200, StartTime: 2, Found: true}
			return nil
		},
	}
	if err := restartDaemonSpecsWith(deps, []daemonSpec{ipsecDaemonSpecs[0]}); err != nil {
		t.Fatalf("charon-only restart: %v", err)
	}
	if !restarted["strongSwan"] {
		t.Fatal("strongSwan must have been restarted")
	}
	if restarted["xl2tpd"] {
		t.Fatal("xl2tpd must NOT be restarted by a charon-only restart")
	}
}
