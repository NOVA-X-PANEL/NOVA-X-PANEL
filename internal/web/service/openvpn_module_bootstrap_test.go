package service

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestModuleDefaultStaysDeletedAfterAdminDelete pins the bootstrap
// trap fix: the module surface bootstraps its default lazily on first
// use, but once an admin deletes the module scope's last inbound, no
// later surface call (list, status, client create — all of which
// funnel through ensureModuleDefaultInbound) may resurrect it. The
// persisted openvpn_module_bootstrapped marker is what separates
// "never initialised" from "admin deleted it". Explicit creation of a
// new module inbound afterwards still works and becomes the default.
func TestModuleDefaultStaysDeletedAfterAdminDelete(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()
	ovpn := NewOpenVPNService()
	kind := model.VpnInboundKindOpenVPN

	// Fresh surface: the first ensure bootstraps the module default
	// and persists the initialised marker.
	def, err := ovpn.EnsureModuleDefaultInbound()
	if err != nil || def == nil {
		t.Fatalf("first ensure must bootstrap the module default: %v %+v", err, def)
	}
	if def.EffectiveScope() != model.VpnScopeModule || !def.IsDefault {
		t.Fatalf("bootstrapped row must be the module-scope default: %+v", def)
	}
	if !moduleBootstrapped() {
		t.Fatal("bootstrap must persist the initialised marker")
	}

	// The admin deletes the module scope's only inbound.
	if err := svc.DeleteInbound(def.Id); err != nil {
		t.Fatalf("deleting the sole module default must succeed: %v", err)
	}

	// No surface call may bring it back.
	again, err := ovpn.EnsureModuleDefaultInbound()
	if err != nil {
		t.Fatal(err)
	}
	if again != nil {
		t.Fatalf("deleted module default must stay deleted, ensure resurrected %+v", again)
	}
	rows, err := svc.ListInboundsScoped(kind, model.VpnScopeModule)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("module scope must stay empty after the delete, got %+v", rows)
	}

	// Explicit creation still works and becomes the scope's default;
	// ensure then returns that row instead of bootstrapping its own.
	manual := &model.VpnInbound{
		Kind: kind, Name: "manual", Remark: "Manual",
		Port: 1201, Proto: "tcp", Subnet: "10.15.0.0/24", Enable: true,
		Scope: model.VpnScopeModule, Settings: `{"authMode":"userpass"}`,
	}
	if err := svc.CreateInbound(manual); err != nil {
		t.Fatalf("CreateInbound(manual): %v", err)
	}
	got, err := ovpn.EnsureModuleDefaultInbound()
	if err != nil || got == nil || got.Id != manual.Id {
		t.Fatalf("ensure must return the manually created default, got %+v err %v", got, err)
	}
}
