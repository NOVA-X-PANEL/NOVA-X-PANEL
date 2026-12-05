package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// fakeSystemctlOnly installs a fake `systemctl` — and nothing else — on
// a restricted PATH, and returns the path of the argv log it appends
// to. With no systemd-run on PATH, the service's privileged exec falls
// back to direct exec and finds the fake, so a sync's systemctl calls
// become observable without a live systemd.
func fakeSystemctlOnly(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "systemctl.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + logPath + "\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return logPath
}

func readSystemctlCalls(t *testing.T, logPath string) []string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("expected at least one systemctl call: %v", err)
	}
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			calls = append(calls, line)
		}
	}
	return calls
}

// TestSyncDisabledOpenVPNInboundStopsOnlyItsDaemon pins Fix 2: syncing
// a DISABLED OpenVPN inbound stops and disables exactly its own unit —
// per-port, like an Xray inbound — for a regular inbound, for the
// legacy-layout "server", and for a module-scope inbound (whose unit
// carries the mod- prefix). No other unit is touched, and nothing is
// started.
func TestSyncDisabledOpenVPNInboundStopsOnlyItsDaemon(t *testing.T) {
	cases := []struct {
		name     string
		inbound  *model.VpnInbound
		wantCall string
	}{
		{
			name: "regular inbound",
			inbound: &model.VpnInbound{
				Kind: model.VpnInboundKindOpenVPN, Name: "eu-west",
				Enable: false, Scope: model.VpnScopeInbound,
			},
			wantCall: "disable --now openvpn-server@eu-west.service",
		},
		{
			name: "legacy layout",
			inbound: &model.VpnInbound{
				Kind: model.VpnInboundKindOpenVPN, Name: "server",
				Enable: false, Scope: model.VpnScopeInbound,
			},
			wantCall: "disable --now openvpn-server@server.service",
		},
		{
			name: "module scope",
			inbound: &model.VpnInbound{
				Kind: model.VpnInboundKindOpenVPN, Name: "eu-west",
				Enable: false, Scope: model.VpnScopeModule,
			},
			wantCall: "disable --now openvpn-server@mod-eu-west.service",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logPath := fakeSystemctlOnly(t)
			svc := NewOpenVPNService()
			if err := svc.SyncOpenVPNInbound(tc.inbound); err != nil {
				t.Fatalf("SyncOpenVPNInbound(disabled): %v", err)
			}
			calls := readSystemctlCalls(t, logPath)
			if len(calls) != 1 || calls[0] != tc.wantCall {
				t.Fatalf("systemctl calls = %v, want exactly [%q]", calls, tc.wantCall)
			}
		})
	}
}
