package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestOpenVPNLogRotateConfig pins F1's logrotate stanza: size-based
// rotation of the daemon logs, copytruncate so the running daemon keeps
// its fd, covering both the legacy log and the per-inbound logs.
func TestOpenVPNLogRotateConfig(t *testing.T) {
	cfg := openVPNLogRotateConfig()
	for _, want := range []string{
		"/var/log/openvpn/openvpn.log",
		"/var/log/openvpn/openvpn-*.log",
		"size 50M",
		"rotate 3",
		"copytruncate",
		"missingok",
		"notifempty",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("logrotate config missing %q:\n%s", want, cfg)
		}
	}
}

// TestEnsureOpenVPNLogrotate installs the config when missing and is a
// no-op when it is already in place.
func TestEnsureOpenVPNLogrotate(t *testing.T) {
	dir := t.TempDir()
	old := openVPNLogRotatePath
	openVPNLogRotatePath = filepath.Join(dir, "x-ui-openvpn")
	t.Cleanup(func() { openVPNLogRotatePath = old })

	ensureOpenVPNLogrotate()
	data, err := os.ReadFile(openVPNLogRotatePath)
	if err != nil {
		t.Fatalf("logrotate config not written: %v", err)
	}
	if string(data) != openVPNLogRotateConfig() {
		t.Fatalf("logrotate config = %q, want the pinned stanza", string(data))
	}
	// Second call: already in place, content unchanged.
	ensureOpenVPNLogrotate()
	data2, err := os.ReadFile(openVPNLogRotatePath)
	if err != nil || string(data2) != openVPNLogRotateConfig() {
		t.Fatalf("second ensure changed the config: %q (err %v)", string(data2), err)
	}
}

// TestCapOpenVPNLogFile pins the panel-side cap: a log over the limit
// is truncated to its tail, a log under the limit is untouched, and a
// missing file is a no-op.
func TestCapOpenVPNLogFile(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&sb, "line %04d\n", i)
	}
	content := sb.String()

	big := filepath.Join(dir, "openvpn-big.log")
	if err := os.WriteFile(big, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if !capOpenVPNLogFile(big, 200, 100) {
		t.Fatal("oversize log was not capped")
	}
	kept, err := os.ReadFile(big)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) > 100 {
		t.Fatalf("capped log size = %d, want <= 100", len(kept))
	}
	if !strings.Contains(string(kept), "line 0099\n") {
		t.Fatalf("capped log lost the tail: %q", string(kept))
	}
	if strings.Contains(string(kept), "line 0000\n") {
		t.Fatalf("capped log kept the head: %q", string(kept))
	}

	small := filepath.Join(dir, "openvpn-small.log")
	if err := os.WriteFile(small, []byte("tiny\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if capOpenVPNLogFile(small, 200, 100) {
		t.Fatal("small log must not be capped")
	}
	if got, _ := os.ReadFile(small); string(got) != "tiny\n" {
		t.Fatalf("small log changed: %q", string(got))
	}

	if capOpenVPNLogFile(filepath.Join(dir, "missing.log"), 200, 100) {
		t.Fatal("missing log must not report capped")
	}
}

func TestIsOpenVPNStatusLog(t *testing.T) {
	for _, p := range []string{
		"/var/log/openvpn/openvpn-status.log",
		"/var/log/openvpn/openvpn-status-eu-west.log",
	} {
		if !isOpenVPNStatusLog(p) {
			t.Fatalf("%s must be a status log", p)
		}
	}
	for _, p := range []string{
		"/var/log/openvpn/openvpn.log",
		"/var/log/openvpn/openvpn-eu-west.log",
	} {
		if isOpenVPNStatusLog(p) {
			t.Fatalf("%s must not be a status log", p)
		}
	}
}

// TestRenderOpenVPNServerConfigVerb pins the F1 verb drop: daemon
// configs log at verb 1 (errors + connect/disconnect notices), not the
// routine TLS chatter of verb 3 that fed the unbounded log.
func TestRenderOpenVPNServerConfigVerb(t *testing.T) {
	ib := &model.VpnInbound{
		Id: 7, Kind: model.VpnInboundKindOpenVPN, Name: "eu-west",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
	}
	conf := RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: "userpass"})
	if !strings.Contains(conf, "verb 1\n") {
		t.Fatalf("daemon config must render verb 1:\n%s", conf)
	}
	if strings.Contains(conf, "verb 3") {
		t.Fatalf("daemon config must not render verb 3:\n%s", conf)
	}
	if !strings.Contains(conf, "log-append /var/log/openvpn/openvpn-eu-west.log") {
		t.Fatalf("daemon config must keep its log-append line:\n%s", conf)
	}
}
