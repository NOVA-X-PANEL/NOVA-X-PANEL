package service

import (
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestPlanOpenVPNDaemonReconcile pins Fix 3.3's decision core: given
// the registry rows and the config files present in the server dir,
// the plan stops disabled inbounds' daemons (files kept) and removes
// orphans outright (files removed) — while enabled inbounds, in either
// surface scope, are never touched. (The executor's systemctl calls
// have no fake seam in this codebase, so per the fix design only the
// pure plan is unit-tested.)
func TestPlanOpenVPNDaemonReconcile(t *testing.T) {
	kind := model.VpnInboundKindOpenVPN
	inbounds := []model.VpnInbound{
		{Kind: kind, Name: "server", Scope: model.VpnScopeInbound, Enable: true},
		{Kind: kind, Name: "eu-west", Scope: model.VpnScopeInbound, Enable: false},
		{Kind: kind, Name: "one", Scope: model.VpnScopeModule, Enable: true},
		{Kind: kind, Name: "two", Scope: model.VpnScopeModule, Enable: false},
	}
	confs := []string{"server", "eu-west", "mod-one", "mod-two", "ghost"}

	actions := planOpenVPNDaemonReconcile(inbounds, confs, "/etc/openvpn/server")
	if len(actions) != 3 {
		t.Fatalf("actions = %+v, want 3 (eu-west, mod-two, ghost)", actions)
	}
	byName := make(map[string]ovpnDaemonReconcileAction, len(actions))
	for _, a := range actions {
		byName[a.RuntimeName] = a
	}

	// Enabled inbounds of both scopes are untouched.
	for _, rn := range []string{"server", "mod-one"} {
		if _, ok := byName[rn]; ok {
			t.Fatalf("enabled inbound %s must not appear in the plan", rn)
		}
	}

	// Disabled inbounds: stop-only, generated files kept.
	for _, rn := range []string{"eu-west", "mod-two"} {
		a, ok := byName[rn]
		if !ok {
			t.Fatalf("disabled inbound %s missing from the plan", rn)
		}
		if a.Orphan {
			t.Fatalf("%s: disabled inbound must not be planned as orphan", rn)
		}
		if a.Unit != "openvpn-server@"+rn {
			t.Fatalf("%s: unit = %q", rn, a.Unit)
		}
		if a.ConfPath != "/etc/openvpn/server/"+rn+".conf" {
			t.Fatalf("%s: conf path = %q", rn, a.ConfPath)
		}
	}

	// Orphan: no registry row — stop AND remove conf + CCD dir.
	ghost, ok := byName["ghost"]
	if !ok {
		t.Fatal("orphan daemon ghost missing from the plan")
	}
	if !ghost.Orphan {
		t.Fatal("ghost must be planned as orphan")
	}
	if ghost.Unit != "openvpn-server@ghost" ||
		ghost.ConfPath != "/etc/openvpn/server/ghost.conf" ||
		ghost.CcdDir != "/etc/openvpn/ccd-ghost" {
		t.Fatalf("ghost action = %+v", ghost)
	}

	// No config files on disk → nothing to do.
	if got := planOpenVPNDaemonReconcile(inbounds, nil, "/etc/openvpn/server"); len(got) != 0 {
		t.Fatalf("empty server dir must plan no actions, got %+v", got)
	}
	// A registry row without a config file is not the plan's business
	// (sync materialises it on demand).
	if got := planOpenVPNDaemonReconcile(inbounds, []string{"server"}, "/etc/openvpn/server"); len(got) != 0 {
		t.Fatalf("enabled-only confs must plan no actions, got %+v", got)
	}
}
