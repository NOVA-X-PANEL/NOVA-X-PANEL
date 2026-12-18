package service

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestOcInboundRuntimeMapping(t *testing.T) {
	def := ocInboundRuntime(&model.VpnInbound{Kind: "openconnect", Name: "default", IsDefault: true})
	if !def.IsDefault {
		t.Fatal("default inbound must map to the default runtime")
	}
	for name, gotWant := range map[string][2]string{
		"conf":    {def.ConfPath, "/etc/ocserv/ocserv.conf"},
		"passwd":  {def.PasswdPath, "/etc/ocserv/ocpasswd"},
		"peruser": {def.PerUserDir, "/etc/ocserv/config-per-user"},
		"cert":    {def.CertPath, "/etc/ocserv/server-cert.pem"},
		"key":     {def.KeyPath, "/etc/ocserv/server-key.pem"},
		"socket":  {def.SocketPath, "/var/run/ocserv-socket"},
		"spool":   {def.SpoolDir, "/var/lib/x-ui/ocserv-spool"},
		"unit":    {def.UnitName, "ocserv.service"},
	} {
		if gotWant[0] != gotWant[1] {
			t.Fatalf("default runtime %s = %q, want legacy %q", name, gotWant[0], gotWant[1])
		}
	}
	if got := ocInboundRuntime(nil); !got.IsDefault || got.ConfPath != "/etc/ocserv/ocserv.conf" {
		t.Fatalf("nil inbound must map to the legacy layout, got %+v", got)
	}

	named := ocInboundRuntime(&model.VpnInbound{Kind: "openconnect", Name: "eu-west", Port: 8443})
	if named.IsDefault {
		t.Fatal("named inbound must not be the default runtime")
	}
	for name, gotWant := range map[string][2]string{
		"dir":     {named.Dir, "/etc/ocserv/instances/eu-west"},
		"conf":    {named.ConfPath, "/etc/ocserv/instances/eu-west/ocserv.conf"},
		"passwd":  {named.PasswdPath, "/etc/ocserv/instances/eu-west/ocpasswd"},
		"peruser": {named.PerUserDir, "/etc/ocserv/instances/eu-west/config-per-user"},
		"cert":    {named.CertPath, "/etc/ocserv/instances/eu-west/server-cert.pem"},
		"key":     {named.KeyPath, "/etc/ocserv/instances/eu-west/server-key.pem"},
		"socket":  {named.SocketPath, "/var/run/ocserv-socket-eu-west"},
		"spool":   {named.SpoolDir, "/var/lib/x-ui/ocserv-spool-eu-west"},
		"unit":    {named.UnitName, "nova-oc@eu-west"},
	} {
		if gotWant[0] != gotWant[1] {
			t.Fatalf("named runtime %s = %q, want %q", name, gotWant[0], gotWant[1])
		}
	}
}

func TestOcctlArgsAddressesNamedInboundSocket(t *testing.T) {
	rt := ocInboundRuntime(&model.VpnInbound{Kind: "openconnect", Name: "named"})
	got := occtlArgs(rt, "--json", "show", "users")
	want := []string{"--socket-file", "/var/run/occtl-named.socket", "--json", "show", "users"}
	if !slices.Equal(got, want) {
		t.Fatalf("occtl arguments = %q, want %q", got, want)
	}
}

func TestRenderOcservConfigForKnobs(t *testing.T) {
	ib := &model.VpnInbound{Kind: "openconnect", Name: "eu-west", Port: 8443, Subnet: "10.20.0.0/24"}
	rt := ocInboundRuntime(ib)

	// Defaults from an empty Settings object.
	st := parseOcInboundSettings(ib)
	if !st.Dtls || !st.CiscoClientCompat || st.CookieTimeout != 300 || st.UdpPort != 8443 {
		t.Fatalf("settings defaults wrong: %+v", st)
	}
	conf := RenderOcservConfigFor(rt, ib, st)
	for _, want := range []string{
		"tcp-port = 8443",
		"udp-port = 8443",
		"ipv4-network = 10.20.0.0/24",
		"cookie-timeout = 300",
		"cisco-client-compat = true",
		`auth = "plain[passwd=/etc/ocserv/instances/eu-west/ocpasswd]"`,
		"config-per-user = /etc/ocserv/instances/eu-west/config-per-user",
		"server-cert = /etc/ocserv/instances/eu-west/server-cert.pem",
		"server-key = /etc/ocserv/instances/eu-west/server-key.pem",
		"socket-file = /var/run/ocserv-socket-eu-west",
		"occtl-socket-file = /var/run/occtl-eu-west.socket",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("config missing %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "idle-timeout") || strings.Contains(conf, "\ndpd =") || strings.Contains(conf, "mobile-dpd") {
		t.Fatalf("idle/dpd lines must be omitted when zero:\n%s", conf)
	}

	// DTLS off → no udp-port line; compat off → no cisco-client-compat.
	ib2 := &model.VpnInbound{Kind: "openconnect", Name: "eu-west", Port: 8443, Subnet: "10.20.0.0/24",
		Settings: `{"dtls":false,"ciscoClientCompat":false,"cookieTimeout":120,"idleTimeout":600,"dpd":45,"mobileDpd":900,"udpPort":9443,"camouflageSecret":"shh"}`}
	st2 := parseOcInboundSettings(ib2)
	if st2.Dtls || st2.CiscoClientCompat || st2.CookieTimeout != 120 || st2.UdpPort != 9443 {
		t.Fatalf("settings parse wrong: %+v", st2)
	}
	conf2 := RenderOcservConfigFor(rt, ib2, st2)
	if strings.Contains(conf2, "udp-port") {
		t.Fatalf("udp-port line must be omitted when DTLS is off:\n%s", conf2)
	}
	if strings.Contains(conf2, "cisco-client-compat") {
		t.Fatalf("cisco-client-compat must be omitted when disabled:\n%s", conf2)
	}
	for _, want := range []string{
		"cookie-timeout = 120",
		"idle-timeout = 600",
		"dpd = 45",
		"mobile-dpd = 900",
		`camouflage-secret = "shh"`,
	} {
		if !strings.Contains(conf2, want) {
			t.Fatalf("config missing %q:\n%s", want, conf2)
		}
	}

	// DTLS on with a distinct UDP port.
	st3 := st2
	st3.Dtls = true
	conf3 := RenderOcservConfigFor(rt, ib2, st3)
	if !strings.Contains(conf3, "udp-port = 9443") {
		t.Fatalf("udp-port must use the settings value when DTLS is on:\n%s", conf3)
	}
}

func TestOcPerUserConfigSpeedLimit(t *testing.T) {
	content := ocPerUserConfigContent(3, 512)
	for _, want := range []string{
		"max-same-clients = 3",
		"rx-data-rate = 512000",
		"tx-data-rate = 512000",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("per-user config missing %q:\n%s", want, content)
		}
	}
	if got := ocPerUserConfigContent(3, 0); strings.Contains(got, "data-rate") {
		t.Fatalf("no rate lines expected without a speed limit:\n%s", got)
	}
	if got := ocPerUserConfigContent(0, 0); got != "" {
		t.Fatalf("expected empty content without caps, got %q", got)
	}

	// The writer lands the content in the inbound's own per-user dir.
	rt := ocInboundRuntime(&model.VpnInbound{Kind: "openconnect", Name: "eu-west"})
	rt.PerUserDir = filepath.Join(t.TempDir(), "config-per-user")
	svc := NewOpenConnectService()
	svc.syncPerUserConfigFor(rt, "alice", 2, 256)
	data, err := os.ReadFile(filepath.Join(rt.PerUserDir, "alice"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "rx-data-rate = 256000") || !strings.Contains(string(data), "max-same-clients = 2") {
		t.Fatalf("written per-user config wrong:\n%s", data)
	}
	svc.syncPerUserConfigFor(rt, "alice", 0, 0)
	if _, err := os.Stat(filepath.Join(rt.PerUserDir, "alice")); !os.IsNotExist(err) {
		t.Fatal("per-user file must be removed when no caps remain")
	}
}

func TestParseInboundIdsInput(t *testing.T) {
	if got := parseInboundIdsInput("[1,2]"); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("JSON form: got %v", got)
	}
	if got := parseInboundIdsInput("3, 4"); len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Fatalf("comma form: got %v", got)
	}
	if got := parseInboundIdsInput(""); got != nil {
		t.Fatalf("empty form: got %v", got)
	}
	if got := normalizeInboundIdsInput("2,1"); got != "[1,2]" {
		t.Fatalf("normalize must sort+dedupe via FormatInboundIds, got %q", got)
	}
	if got := normalizeInboundIdsInput(""); got != "" {
		t.Fatalf("empty must normalize to empty (default semantics), got %q", got)
	}
}

func TestOpenConnectSocketCheckErrorIsNotAnEmptySnapshot(t *testing.T) {
	svc := NewOpenConnectService()
	path := filepath.Join(t.TempDir(), "control.sock")
	rt := ocRuntime{ControlPath: path}
	if rows, err := svc.QueryLiveSessionsFor(rt); err != nil || len(rows) != 0 {
		t.Fatalf("missing socket should be idle: rows=%v err=%v", rows, err)
	}
	if runtime.GOOS == "windows" {
		// A NUL yields an invalid-path stat error without requiring
		// Windows symlink privileges. Keep the loop fixture on Unix.
		rt.ControlPath = path + "\x00"
	} else if err := os.Symlink(path, path); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.QueryLiveSessionsFor(rt); err == nil {
		t.Fatal("an unreadable socket must fail the poll, not return an empty snapshot")
	}
}
