package service

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// fixed8 regression tests for the module-only scope gate.
//
// fixed7 fixed the delete CASCADE (DeleteModuleIdentity resolves
// through moduleRowsForDelete), but the controller gate in front of
// it — ModuleIdentityInScope — still resolved existence through the
// DISPLAY resolver, which by design excludes module-scope OpenVPN
// rows. An identity whose only remnant is a module-scope orphan
// (a cert-adoption resurrection: disabled, empty email, empty
// entitlement, owner 0) therefore failed the gate with "client not
// found or not permitted" and the fixed cascade never ran. The same
// display resolution backed the view / update / enable /
// reset-traffic service functions, so every management flow missed
// the orphan the same way. These tests mirror the live shapes
// exactly (the four stuck names on Turkey: test_all_proto,
// qyjisncefj, lwn1bwvxvs, ksmrx).

// seedModuleScopeOrphan inserts the live orphan shape: a module-scope
// OpenVPN row with an empty email, an empty entitlement, no owner,
// disabled — all that remains of the identity. (The enable flag is
// forced after the insert: the column default is true, so a Create
// carrying false would store true — the live rows became disabled
// through updates, like the adoption path writes them.)
func seedModuleScopeOrphan(t *testing.T, name, subId string) {
	t.Helper()
	db := database.GetDB()
	if err := db.Create(&model.OpenVPNUser{
		Name: name, Scope: model.VpnScopeModule,
		SubId: subId, Email: "", InboundIds: "", OwnerAdminId: 0,
	}).Error; err != nil {
		t.Fatalf("seed orphan %s: %v", name, err)
	}
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", name).
		Update("enable", false).Error; err != nil {
		t.Fatalf("disable orphan %s: %v", name, err)
	}
}

// TestModuleIdentityInScopeModuleScopeOrphan is the gate verdict for
// the orphan shape: it exists, an unrestricted (owner) scope sees
// it, and an own-scoped admin who does not own it does not.
func TestModuleIdentityInScopeModuleScopeOrphan(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	seedModuleScopeOrphan(t, "qaorphan1", "ec47ad1094c67bef")

	ownerScope := ClientAccessScope{Mode: ClientAccessAll}
	if exists, inScope := ModuleIdentityInScope(ownerScope, "qaorphan1"); !exists || !inScope {
		t.Fatalf("owner scope: ModuleIdentityInScope = (%v, %v), want (true, true)", exists, inScope)
	}

	otherAdminScope := ClientAccessScope{Mode: ClientAccessOwn, AdminID: 7}
	if exists, inScope := ModuleIdentityInScope(otherAdminScope, "qaorphan1"); !exists || inScope {
		t.Fatalf("non-owner own scope: ModuleIdentityInScope = (%v, %v), want (true, false)", exists, inScope)
	}

	if exists, inScope := ModuleIdentityInScope(ownerScope, "no_such_client"); exists || inScope {
		t.Fatalf("missing identity: ModuleIdentityInScope = (%v, %v), want (false, false)", exists, inScope)
	}
}

// TestModuleIdentityInScopeMixedScopeIdentity: the scope verdict
// covers the FULL matched set. An identity with an inbound-scope row
// owned by admin 7 and a module-scope row owned by nobody (same
// sub_id) is out of scope for admin 7 — one visible row must not
// launder the other surface's row into reach.
func TestModuleIdentityInScopeMixedScopeIdentity(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	const subId = "fixed8mixed00001"
	for _, row := range []model.OpenVPNUser{
		{Name: "mixed_inbound", Enable: true, Scope: model.VpnScopeInbound, SubId: subId, OwnerAdminId: 7},
		{Name: "mixed_module", Enable: false, Scope: model.VpnScopeModule, SubId: subId, OwnerAdminId: 0},
	} {
		row := row
		if err := db.Create(&row).Error; err != nil {
			t.Fatalf("seed %s: %v", row.Name, err)
		}
	}

	admin7 := ClientAccessScope{Mode: ClientAccessOwn, AdminID: 7}
	if exists, inScope := ModuleIdentityInScope(admin7, subId); !exists || inScope {
		t.Fatalf("admin 7 over mixed identity: = (%v, %v), want (true, false)", exists, inScope)
	}
	if exists, inScope := ModuleIdentityInScope(ClientAccessScope{Mode: ClientAccessAll}, subId); !exists || !inScope {
		t.Fatalf("owner over mixed identity: = (%v, %v), want (true, true)", exists, inScope)
	}
}

// TestModuleOrphanManagementOps walks the management flows the gate
// fronts — view, reset-traffic, enable toggle, plan update — over
// the orphan shape. Before fixed8 every one of them resolved through
// the display resolver and answered "client not found".
func TestModuleOrphanManagementOps(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	if err := db.Create(&model.OpenVPNUser{
		Name: "qaorphan1", Scope: model.VpnScopeModule,
		SubId: "ec47ad1094c67bef", Email: "", InboundIds: "", OwnerAdminId: 0,
		TotalGB: 5, Up: 111, Down: 222,
	}).Error; err != nil {
		t.Fatalf("seed orphan: %v", err)
	}
	// Disabled, like the live rows (see seedModuleScopeOrphan).
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "qaorphan1").
		Update("enable", false).Error; err != nil {
		t.Fatalf("disable orphan: %v", err)
	}
	svc := &UnifiedClientService{ops: unifiedStubOps()}

	// View.
	view, ok := GetModuleClientView("qaorphan1")
	if !ok {
		t.Fatal("GetModuleClientView found no view for the module-scope orphan")
	}
	if view.Key != "qaorphan1" || view.SubId != "ec47ad1094c67bef" {
		t.Fatalf("view identity = (%q, %q), want (qaorphan1, ec47ad1094c67bef)", view.Key, view.SubId)
	}
	if view.Enable {
		t.Fatal("view.Enable = true, want false for the disabled orphan")
	}
	if view.TotalGB != 5*1024*1024*1024 {
		t.Fatalf("view.TotalGB = %d, want %d", view.TotalGB, 5*1024*1024*1024)
	}
	if view.UsedBytes != 333 {
		t.Fatalf("view.UsedBytes = %d, want 333", view.UsedBytes)
	}

	// Reset traffic.
	reset, err := svc.ResetModuleIdentityTraffic("qaorphan1")
	if err != nil || !reset {
		t.Fatalf("ResetModuleIdentityTraffic = (%v, %v), want (true, nil)", reset, err)
	}
	var row model.OpenVPNUser
	if err := db.Where("name = ?", "qaorphan1").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Up != 0 || row.Down != 0 {
		t.Fatalf("counters after reset = %d/%d, want 0/0", row.Up, row.Down)
	}

	// Enable toggle.
	changed, err := svc.SetModuleIdentityEnable("qaorphan1", true)
	if err != nil || changed != 1 {
		t.Fatalf("SetModuleIdentityEnable = (%d, %v), want (1, nil)", changed, err)
	}
	if err := db.Where("name = ?", "qaorphan1").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if !row.Enable {
		t.Fatal("orphan row still disabled after the enable toggle")
	}

	// Plan update (10 GiB, limitIp 3, back to disabled).
	if err := svc.UpdateModuleOnlyClient("qaorphan1", 10*1024*1024*1024, 0, 3, false, nil, nil, 0); err != nil {
		t.Fatalf("UpdateModuleOnlyClient: %v", err)
	}
	if err := db.Where("name = ?", "qaorphan1").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.TotalGB != 10 || row.LimitIP != 3 || row.Enable {
		t.Fatalf("row after update = (totalGB %d, limitIP %d, enable %v), want (10, 3, false)",
			row.TotalGB, row.LimitIP, row.Enable)
	}
}
