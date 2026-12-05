package service

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestVpnInboundCRUD exercises the registry: creation rules (first inbound
// of a kind becomes default, name uniqueness, the single-L2TP rule),
// updates that cannot move identity fields, default resolution for legacy
// callers, and inbound deletion (any row, defaults included).
func TestVpnInboundCRUD(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	// The migration already created the four defaults.
	svc := NewVpnInboundService()

	def, err := svc.DefaultInbound(model.VpnInboundKindOpenVPN)
	if err != nil || def == nil {
		t.Fatalf("default openvpn inbound must exist: %v %+v", err, def)
	}

	// Create a second OpenVPN inbound.
	second := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "eu-west", Remark: "EU",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
		Settings: `{"authMode":"cert"}`,
	}
	if err := svc.CreateInbound(second); err != nil {
		t.Fatalf("CreateInbound: %v", err)
	}
	if second.Id == 0 || second.IsDefault {
		t.Fatalf("second inbound must get an id and not be default: %+v", second)
	}

	// Duplicate name rejected.
	dup := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "eu-west"}
	if err := svc.CreateInbound(dup); err == nil {
		t.Fatal("duplicate inbound name must be rejected")
	}
	// Invalid names rejected (they land in unit names and paths).
	for _, bad := range []string{"", "Has Space", "../etc", "-lead", "dot.name"} {
		badIb := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: bad}
		if err := svc.CreateInbound(badIb); err == nil {
			t.Fatalf("invalid inbound name %q must be rejected", bad)
		}
	}
	// A second L2TP inbound is refused (shared stack).
	extraL2tp := &model.VpnInbound{Kind: model.VpnInboundKindL2TP, Name: "l2tp2"}
	if err := svc.CreateInbound(extraL2tp); err == nil {
		t.Fatal("a second L2TP inbound must be rejected")
	}

	// Resolve: 0 and unknown ids fall back to the default; a real id wins.
	if got, err := svc.ResolveInbound(model.VpnInboundKindOpenVPN, 0); err != nil || got.Id != def.Id {
		t.Fatalf("ResolveInbound(0) must be the default, got %+v err %v", got, err)
	}
	if got, err := svc.ResolveInbound(model.VpnInboundKindOpenVPN, second.Id); err != nil || got.Id != second.Id {
		t.Fatalf("ResolveInbound(second) mismatch: %+v err %v", got, err)
	}
	if got, err := svc.ResolveInboundByRef(model.VpnInboundKindOpenVPN, "eu-west"); err != nil || got.Id != second.Id {
		t.Fatalf("ResolveInboundByRef(name) mismatch: %+v err %v", got, err)
	}
	if got, err := svc.ResolveInboundByRef(model.VpnInboundKindOpenVPN, ""); err != nil || got.Id != def.Id {
		t.Fatalf("ResolveInboundByRef(\"\") must be the default: %+v err %v", got, err)
	}

	// Update: remark/port change; kind/name in the payload are ignored.
	second.Remark = "EU West"
	second.Port = 1197
	second.Name = "renamed"
	if err := svc.UpdateInbound(second); err != nil {
		t.Fatalf("UpdateInbound: %v", err)
	}
	reloaded, err := svc.GetInbound(second.Id)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Remark != "EU West" || reloaded.Port != 1197 {
		t.Fatalf("update did not persist: %+v", reloaded)
	}
	if reloaded.Name != "eu-west" {
		t.Fatalf("inbound name must be immutable, got %q", reloaded.Name)
	}

	// The second (non-default) inbound can be deleted; once it is gone
	// the default is the sole inbound of its kind/scope, and deleting
	// it succeeds too, leaving the kind empty. (Deleting a default WITH
	// a successor present promotes the successor instead — see
	// vpn_inbound_delete_test.go.)
	if err := svc.DeleteInbound(second.Id); err != nil {
		t.Fatalf("DeleteInbound(second): %v", err)
	}
	if err := svc.DeleteInbound(def.Id); err != nil {
		t.Fatalf("DeleteInbound(sole default): %v", err)
	}
	var count int64
	if err := db.Model(&model.VpnInbound{}).
		Where("kind = ?", model.VpnInboundKindOpenVPN).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("deleted inbounds still present")
	}
}

// TestEntitledInboundIds pins the compatibility semantics: an empty stored
// list means the default inbound; a stored list is filtered to the kind; a
// list naming only sibling kinds (L2TP user entitled to IKEv2 only, asked
// about L2TP) still falls back to that kind's default.
func TestEntitledInboundIds(t *testing.T) {
	inbounds := []model.VpnInbound{
		{Id: 1, Kind: model.VpnInboundKindIKEv2, Name: "ikev2", IsDefault: true},
		{Id: 2, Kind: model.VpnInboundKindIKEv2, Name: "ikev2-b"},
		{Id: 3, Kind: model.VpnInboundKindL2TP, Name: "l2tp", IsDefault: true},
	}
	if got := EntitledInboundIds("", model.VpnInboundKindIKEv2, inbounds); len(got) != 1 || got[0] != 1 {
		t.Fatalf("empty entitlement must resolve to the IKEv2 default, got %v", got)
	}
	if got := EntitledInboundIds("[1,2]", model.VpnInboundKindIKEv2, inbounds); len(got) != 2 {
		t.Fatalf("stored IKEv2 list must be honoured, got %v", got)
	}
	if got := EntitledInboundIds("[1,3]", model.VpnInboundKindL2TP, inbounds); len(got) != 1 || got[0] != 3 {
		t.Fatalf("stored list must filter to the L2TP kind, got %v", got)
	}
	if got := EntitledInboundIds("[2]", model.VpnInboundKindL2TP, inbounds); len(got) != 1 || got[0] != 3 {
		t.Fatalf("kind-less stored list must fall back to the L2TP default, got %v", got)
	}
	if !UserEntitledTo("[2]", &inbounds[1], inbounds) {
		t.Fatal("user with [2] must be entitled to inbound 2")
	}
	if UserEntitledTo("[2]", &inbounds[0], inbounds) {
		t.Fatal("user with [2] must NOT be entitled to the default inbound 1")
	}
	// Garbage stored values behave like empty (legacy default).
	if got := EntitledInboundIds("not-json", model.VpnInboundKindIKEv2, inbounds); len(got) != 1 || got[0] != 1 {
		t.Fatalf("garbage entitlement must resolve to the default, got %v", got)
	}
}
