package service

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// These tests pin the delete semantics for DEFAULT inbounds: a default
// may be deleted when a successor exists in the same kind (and, for
// OpenVPN, the same surface scope) — the oldest remaining inbound is
// promoted in the same transaction. A sole default is deleted too,
// leaving its kind/scope with no inbound (and no default) at all.

// TestDeleteDefaultInboundPromotesSuccessor: deleting a default with a
// second inbound present succeeds, the second inbound becomes the
// default, and legacy resolution (empty entitlement / id 0) lands on it.
func TestDeleteDefaultInboundPromotesSuccessor(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()
	kind := model.VpnInboundKindOpenConnect

	def, err := svc.DefaultInbound(kind)
	if err != nil || def == nil {
		t.Fatalf("default %s inbound must exist: %v %+v", kind, err, def)
	}
	second := &model.VpnInbound{
		Kind: kind, Name: "oc-second", Remark: "Second",
		Port: 4444, Subnet: "10.12.0.0/24", Enable: true,
	}
	if err := svc.CreateInbound(second); err != nil {
		t.Fatalf("CreateInbound: %v", err)
	}
	if second.IsDefault {
		t.Fatal("second inbound must not start as default")
	}

	if err := svc.DeleteInbound(def.Id); err != nil {
		t.Fatalf("deleting a default with a successor must succeed: %v", err)
	}
	if _, err := svc.GetInbound(def.Id); err == nil {
		t.Fatal("deleted default must be gone")
	}
	reloaded, err := svc.GetInbound(second.Id)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.IsDefault {
		t.Fatalf("successor must be promoted to default: %+v", reloaded)
	}
	if got, err := svc.DefaultInbound(kind); err != nil || got == nil || got.Id != second.Id {
		t.Fatalf("DefaultInbound must resolve to the successor, got %+v err %v", got, err)
	}
	if got, err := svc.ResolveInbound(kind, 0); err != nil || got.Id != second.Id {
		t.Fatalf("ResolveInbound(0) must resolve to the successor, got %+v err %v", got, err)
	}
	rows, err := svc.ListInbounds(kind)
	if err != nil {
		t.Fatal(err)
	}
	if got := EntitledInboundIds("", kind, rows); len(got) != 1 || got[0] != second.Id {
		t.Fatalf("empty entitlement must fall back to the successor, got %v", got)
	}
}

// TestDeleteSoleDefaultInboundSucceeds: a default that is the only
// inbound of its kind can be deleted too — the kind is left with no
// inbound and no default, and resolution reports that cleanly.
func TestDeleteSoleDefaultInboundSucceeds(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()
	kind := model.VpnInboundKindOpenConnect

	def, err := svc.DefaultInbound(kind)
	if err != nil || def == nil {
		t.Fatalf("default %s inbound must exist: %v %+v", kind, err, def)
	}
	if err := svc.DeleteInbound(def.Id); err != nil {
		t.Fatalf("deleting the sole default inbound must succeed: %v", err)
	}
	if _, err := svc.GetInbound(def.Id); err == nil {
		t.Fatal("deleted sole default must be gone")
	}
	rows, err := svc.ListInbounds(kind)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("kind must be left with zero inbounds, got %+v", rows)
	}
	if got, err := svc.DefaultInbound(kind); err != nil || got != nil {
		t.Fatalf("DefaultInbound must report no default, got %+v err %v", got, err)
	}
	if got := EntitledInboundIds("", kind, rows); len(got) != 0 {
		t.Fatalf("entitlement resolution over zero inbounds must be empty, got %v", got)
	}
}

// TestDeleteOpenVPNDefaultScopeIsolation: OpenVPN promotion never
// crosses the surface scopes. Deleting the inbound-scope default
// promotes only the inbound-scope successor; the module-scope default
// is untouched. A scope's sole default can be deleted as well — the
// other scope's rows never count as its successor, so the scope is
// left empty rather than inheriting across the split.
func TestDeleteOpenVPNDefaultScopeIsolation(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()
	kind := model.VpnInboundKindOpenVPN

	inboundDefault, err := svc.DefaultInboundScoped(kind, model.VpnScopeInbound)
	if err != nil || inboundDefault == nil {
		t.Fatalf("inbound-scope default must exist: %v %+v", err, inboundDefault)
	}
	inboundSecond := &model.VpnInbound{
		Kind: kind, Name: "eu-west", Remark: "EU",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
		Scope: model.VpnScopeInbound, Settings: `{"authMode":"cert"}`,
	}
	if err := svc.CreateInbound(inboundSecond); err != nil {
		t.Fatalf("CreateInbound(inbound second): %v", err)
	}
	moduleDefault := &model.VpnInbound{
		Kind: kind, Name: "modone", Remark: "Module one",
		Port: 1199, Proto: "tcp", Subnet: "10.13.0.0/24", Enable: true,
		Scope: model.VpnScopeModule, Settings: `{"authMode":"userpass"}`,
	}
	if err := svc.CreateInbound(moduleDefault); err != nil {
		t.Fatalf("CreateInbound(module): %v", err)
	}
	if !moduleDefault.IsDefault {
		t.Fatal("first module-scope inbound must be the module default")
	}

	// Delete the inbound-scope default: the inbound-scope successor is
	// promoted; the module default is not disturbed.
	if err := svc.DeleteInbound(inboundDefault.Id); err != nil {
		t.Fatalf("deleting the inbound default with an in-scope successor must succeed: %v", err)
	}
	if got, err := svc.DefaultInboundScoped(kind, model.VpnScopeInbound); err != nil || got == nil || got.Id != inboundSecond.Id {
		t.Fatalf("inbound default must be the in-scope successor, got %+v err %v", got, err)
	}
	if got, err := svc.DefaultInboundScoped(kind, model.VpnScopeModule); err != nil || got == nil || got.Id != moduleDefault.Id {
		t.Fatalf("module default must be untouched, got %+v err %v", got, err)
	}

	// The module default is now the SOLE module-scope inbound: the only
	// other OpenVPN inbound lives in the inbound scope, which must not
	// count as a successor — no cross-scope promotion may happen. The
	// delete itself succeeds and leaves the module scope empty, while
	// the inbound scope's default is untouched.
	if err := svc.DeleteInbound(moduleDefault.Id); err != nil {
		t.Fatalf("deleting the sole module default must succeed: %v", err)
	}
	if got, err := svc.DefaultInboundScoped(kind, model.VpnScopeModule); err != nil || got != nil {
		t.Fatalf("module scope must be left without a default, got %+v err %v", got, err)
	}
	if got, err := svc.DefaultInboundScoped(kind, model.VpnScopeInbound); err != nil || got == nil || got.Id != inboundSecond.Id {
		t.Fatalf("inbound default must be untouched by the module delete, got %+v err %v", got, err)
	}
	// Vice versa: the promoted inbound default is now sole in its scope
	// too, and deleting it succeeds the same way, leaving both scopes
	// with no OpenVPN inbound at all.
	if err := svc.DeleteInbound(inboundSecond.Id); err != nil {
		t.Fatalf("deleting the sole inbound-scope default must succeed: %v", err)
	}
	rows, err := svc.ListInbounds(kind)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("both scopes must be empty at the end, got %+v", rows)
	}
}

// TestDeleteDefaultInboundKeepsUsersIntact pins the standing product
// rule: deleting an inbound — default or not — NEVER deletes or mutates
// its users. The OpenVPN user rows survive byte-intact (password,
// traffic counters, entitlement string, subId), and a stored entitlement
// left dangling by the delete resolves to the promoted default via
// EntitledInboundIds.
func TestDeleteDefaultInboundKeepsUsersIntact(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	svc := NewVpnInboundService()
	kind := model.VpnInboundKindOpenVPN

	def, err := svc.DefaultInboundScoped(kind, model.VpnScopeInbound)
	if err != nil || def == nil {
		t.Fatalf("inbound-scope default must exist: %v %+v", err, def)
	}
	successor := &model.VpnInbound{
		Kind: kind, Name: "eu-west", Remark: "EU",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
		Scope: model.VpnScopeInbound, Settings: `{"authMode":"userpass"}`,
	}
	if err := svc.CreateInbound(successor); err != nil {
		t.Fatalf("CreateInbound(successor): %v", err)
	}

	seed := []*model.OpenVPNUser{
		{
			Name: "dangling", Password: "s3cret", Enable: true,
			TotalGB: 50, ExpiryTime: 1893456000000, LimitIP: 2,
			Up: 123456789, Down: 987654321,
			Scope: model.VpnScopeInbound, SubId: "sub-dangling",
			Email: "dangling@example.com",
			// Entitled ONLY to the inbound about to be deleted.
			InboundIds: model.FormatInboundIds([]int{def.Id}),
			StaticIp:   "10.8.0.200",
		},
		{
			Name: "legacy", Password: "hunter2", Enable: false,
			Up: 42, Down: 43,
			Scope: model.VpnScopeInbound, SubId: "sub-legacy",
			// Empty entitlement: the pre-multi-inbound shape.
			InboundIds: "",
		},
	}
	for _, u := range seed {
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("seed user %s: %v", u.Name, err)
		}
	}

	if err := svc.DeleteInbound(def.Id); err != nil {
		t.Fatalf("deleting the default with a successor must succeed: %v", err)
	}

	for _, want := range seed {
		var got model.OpenVPNUser
		if err := db.Where("name = ?", want.Name).First(&got).Error; err != nil {
			t.Fatalf("user %s must survive the inbound delete: %v", want.Name, err)
		}
		if !reflect.DeepEqual(*want, got) {
			t.Fatalf("user %s must stay byte-intact:\nwant %+v\ngot  %+v", want.Name, *want, got)
		}
	}

	rows, err := svc.ListInbounds(kind)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range seed {
		got := EntitledInboundIds(u.InboundIds, kind, rows)
		if len(got) != 1 || got[0] != successor.Id {
			t.Fatalf("user %s entitlement %q must fall back to the promoted default %d, got %v",
				u.Name, u.InboundIds, successor.Id, got)
		}
	}
}

// TestDeleteSoleDefaultInboundKeepsUsersIntact extends the standing
// users-are-never-deleted rule to the sole-default case: deleting the
// ONLY inbound of a kind leaves its users' rows byte-intact, and their
// entitlements resolve to nothing (no default remains to fall back to)
// instead of erroring or pointing at another scope's inbound.
func TestDeleteSoleDefaultInboundKeepsUsersIntact(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	svc := NewVpnInboundService()
	kind := model.VpnInboundKindOpenVPN

	def, err := svc.DefaultInboundScoped(kind, model.VpnScopeInbound)
	if err != nil || def == nil {
		t.Fatalf("inbound-scope default must exist: %v %+v", err, def)
	}

	seed := []*model.OpenVPNUser{
		{
			Name: "only-entitled", Password: "s3cret", Enable: true,
			TotalGB: 50, ExpiryTime: 1893456000000, LimitIP: 2,
			Up: 123456789, Down: 987654321,
			Scope: model.VpnScopeInbound, SubId: "sub-only-entitled",
			Email: "only@example.com",
			// Entitled ONLY to the inbound about to be deleted.
			InboundIds: model.FormatInboundIds([]int{def.Id}),
			StaticIp:   "10.8.0.200",
		},
		{
			Name: "legacy-empty", Password: "hunter2", Enable: false,
			Up: 42, Down: 43,
			Scope: model.VpnScopeInbound, SubId: "sub-legacy-empty",
			// Empty entitlement: the pre-multi-inbound shape, which
			// used to fall back to the default that is about to go.
			InboundIds: "",
		},
	}
	for _, u := range seed {
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("seed user %s: %v", u.Name, err)
		}
	}

	if err := svc.DeleteInbound(def.Id); err != nil {
		t.Fatalf("deleting the sole default must succeed: %v", err)
	}

	for _, want := range seed {
		var got model.OpenVPNUser
		if err := db.Where("name = ?", want.Name).First(&got).Error; err != nil {
			t.Fatalf("user %s must survive the sole-default delete: %v", want.Name, err)
		}
		if !reflect.DeepEqual(*want, got) {
			t.Fatalf("user %s must stay byte-intact:\nwant %+v\ngot  %+v", want.Name, *want, got)
		}
	}

	rows, err := svc.ListInbounds(kind)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range seed {
		if got := EntitledInboundIds(u.InboundIds, kind, rows); len(got) != 0 {
			t.Fatalf("user %s entitlement %q must resolve to nothing once the kind is empty, got %v",
				u.Name, u.InboundIds, got)
		}
	}
}

// TestDeleteNonDefaultInboundUnchanged: deleting a non-default inbound
// removes just that row; the default keeps its flag and resolution.
func TestDeleteNonDefaultInboundUnchanged(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()
	kind := model.VpnInboundKindOpenConnect

	def, err := svc.DefaultInbound(kind)
	if err != nil || def == nil {
		t.Fatalf("default %s inbound must exist: %v %+v", kind, err, def)
	}
	second := &model.VpnInbound{
		Kind: kind, Name: "oc-extra", Remark: "Extra",
		Port: 4445, Subnet: "10.14.0.0/24", Enable: true,
	}
	if err := svc.CreateInbound(second); err != nil {
		t.Fatalf("CreateInbound: %v", err)
	}
	if err := svc.DeleteInbound(second.Id); err != nil {
		t.Fatalf("DeleteInbound(second): %v", err)
	}
	if _, err := svc.GetInbound(second.Id); err == nil {
		t.Fatal("deleted non-default inbound still present")
	}
	reloaded, err := svc.GetInbound(def.Id)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.IsDefault {
		t.Fatalf("default must keep its flag after a sibling delete: %+v", reloaded)
	}
}
