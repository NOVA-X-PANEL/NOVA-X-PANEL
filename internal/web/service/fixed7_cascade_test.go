package service

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// fixed7 regression tests for the client delete cascade.
//
// The live report behind this round: three clients on the Turkey
// panel could not be deleted at all, and a previously deleted name
// ("ksmrx") permanently blocked re-creation with "client 'ksmrx'
// already exists in OpenVPN". Both trace to the cascade resolving
// rows through the DISPLAY resolver — inbound-scope OpenVPN rows
// only, first match per kind — while the unified-create name check
// counts OpenVPN rows across every scope.

// TestDeleteModuleIdentityModuleScopeOrphan is the ksmrx shape: the
// identity's only remnant is a module-scope OpenVPN row with an empty
// entitlement (cert-adoption orphan). It never folds into the Clients
// list, and the old DeleteModuleIdentity answered "not found" for it.
func TestDeleteModuleIdentityModuleScopeOrphan(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	if err := db.Create(&model.OpenVPNUser{
		Name: "ksmrx", Enable: false, Scope: model.VpnScopeModule,
		SubId: "ec47ad1094c67bef",
	}).Error; err != nil {
		t.Fatalf("seed orphan: %v", err)
	}

	svc := &UnifiedClientService{ops: unifiedStubOps()}
	deleted, err := svc.DeleteModuleIdentity("ksmrx")
	if err != nil {
		t.Fatalf("DeleteModuleIdentity: %v", err)
	}
	if !deleted {
		t.Fatal("DeleteModuleIdentity reported no row for the module-scope orphan")
	}
	if n := countModuleRowByName(t, &model.OpenVPNUser{}, "ksmrx"); n != 0 {
		t.Fatalf("module-scope orphan survived delete (%d rows)", n)
	}
}

// TestDeleteClientVpnAttachmentsAllScopes: a Clients-page delete must
// remove the identity's OpenVPN rows in BOTH scopes — the inbound row
// that folds into the list and a module-scope row carrying the same
// sub_id under a different name.
func TestDeleteClientVpnAttachmentsAllScopes(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	const subId = "fixed7scope00001"
	for _, row := range []any{
		&model.OpenVPNUser{Name: "dual_inbound", Enable: true, SubId: subId, Scope: model.VpnScopeInbound},
		&model.OpenVPNUser{Name: "dual_module", Enable: false, SubId: subId, Scope: model.VpnScopeModule},
		&model.OpenVPNUser{Name: "someone_else", Enable: true, SubId: "fixed7scope00002", Scope: model.VpnScopeModule},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}

	svc := &UnifiedClientService{ops: unifiedStubOps()}
	if err := svc.DeleteClientVpnAttachments(subId, "dual@example.com"); err != nil {
		t.Fatalf("DeleteClientVpnAttachments: %v", err)
	}
	if n := countModuleRowByName(t, &model.OpenVPNUser{}, "dual_inbound"); n != 0 {
		t.Fatalf("inbound-scope row survived (%d)", n)
	}
	if n := countModuleRowByName(t, &model.OpenVPNUser{}, "dual_module"); n != 0 {
		t.Fatalf("module-scope row survived (%d)", n)
	}
	if n := countModuleRowByName(t, &model.OpenVPNUser{}, "someone_else"); n != 1 {
		t.Fatalf("unrelated module-scope row was removed (%d left)", n)
	}
}

// TestDeleteIdentityShapes sweeps the identity shapes the brief calls
// out: deleting each must remove the identity everywhere it exists.
func TestDeleteIdentityShapes(t *testing.T) {
	t.Run("xray-only (no module rows)", func(t *testing.T) {
		dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
		svc := &UnifiedClientService{ops: unifiedStubOps()}
		if err := svc.DeleteClientVpnAttachments("fixed7xray000001", "plain@x"); err != nil {
			t.Fatalf("cascade for a client without module rows: %v", err)
		}
		deleted, err := svc.DeleteModuleIdentity("plain@x")
		if err != nil || deleted {
			t.Fatalf("DeleteModuleIdentity = (%v, %v), want (false, nil)", deleted, err)
		}
	})

	t.Run("module-only openconnect", func(t *testing.T) {
		dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
		db := database.GetDB()
		if err := db.Create(&model.OpenConnectUser{Name: "oc_only", Enable: true, SubId: "fixed7oconl00001"}).Error; err != nil {
			t.Fatal(err)
		}
		svc := &UnifiedClientService{ops: unifiedStubOps()}
		deleted, err := svc.DeleteModuleIdentity("oc_only")
		if err != nil || !deleted {
			t.Fatalf("DeleteModuleIdentity = (%v, %v)", deleted, err)
		}
		if n := countModuleRowByName(t, &model.OpenConnectUser{}, "oc_only"); n != 0 {
			t.Fatalf("openconnect row survived (%d)", n)
		}
	})

	t.Run("module-only ipsec", func(t *testing.T) {
		dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
		db := database.GetDB()
		if err := db.Create(&model.L2TPUser{Name: "ipsec_only", Enable: true, SubId: "fixed7ipsec00001"}).Error; err != nil {
			t.Fatal(err)
		}
		svc := &UnifiedClientService{ops: unifiedStubOps()}
		deleted, err := svc.DeleteModuleIdentity("ipsec_only")
		if err != nil || !deleted {
			t.Fatalf("DeleteModuleIdentity = (%v, %v)", deleted, err)
		}
		if n := countModuleRowByName(t, &model.L2TPUser{}, "ipsec_only"); n != 0 {
			t.Fatalf("l2tp row survived (%d)", n)
		}
	})

	t.Run("folded (all kinds, one identity)", func(t *testing.T) {
		dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
		db := database.GetDB()
		const subId = "fixed7folded0001"
		for _, row := range []any{
			&model.OpenVPNUser{Name: "folded", Enable: true, SubId: subId, Scope: model.VpnScopeInbound},
			&model.OpenConnectUser{Name: "folded", Enable: true, SubId: subId},
			&model.L2TPUser{Name: "folded", Enable: true, SubId: subId},
		} {
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("seed %T: %v", row, err)
			}
		}
		svc := &UnifiedClientService{ops: unifiedStubOps()}
		if err := svc.DeleteClientVpnAttachments(subId, "folded@x"); err != nil {
			t.Fatalf("cascade: %v", err)
		}
		if ovpn, oc, l2tp := countModuleRows(t, "folded"); ovpn+oc+l2tp != 0 {
			t.Fatalf("folded identity survived (ovpn=%d oc=%d l2tp=%d)", ovpn, oc, l2tp)
		}
	})
}

// TestCascadeDeleteIdempotentNotFound: a module delete path reporting
// the row already gone (an earlier partial cascade, or the module's
// own page, removed it first) must not fail the cascade — otherwise a
// retry of the same delete fails forever on the first module that
// already did its part. This is the exact failure the live journal
// showed for L2TP ("client 'test_all_proto' not found").
func TestCascadeDeleteIdempotentNotFound(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	const subId = "fixed7idem000001"
	if err := db.Create(&model.L2TPUser{Name: "gone_already", Enable: true, SubId: subId}).Error; err != nil {
		t.Fatal(err)
	}

	ops := unifiedStubOps()
	ops.deleteIPSec = func(name string) error {
		return errors.New("client 'gone_already' not found")
	}
	svc := &UnifiedClientService{ops: ops}
	if err := svc.DeleteClientVpnAttachments(subId, "gone@x"); err != nil {
		t.Fatalf("cascade must treat not-found as success, got: %v", err)
	}
}

// TestCreateDeleteCreateSameName is the ksmrx re-creation flow end to
// end: create a unified client, delete it through the cascade, then
// create the same name again — the second create must not trip the
// "already exists in OpenVPN" name check on a ghost row.
func TestCreateDeleteCreateSameName(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	ovpnDef, _, _, _ := unifiedDefaults(t)

	svc := &UnifiedClientService{ops: unifiedStubOps()}
	req := UnifiedClientRequest{
		Name:              "ghostrider",
		Password:          "secret1",
		SubId:             "fixed7ghost00001",
		OpenVPNInboundIds: []int{ovpnDef.Id},
	}
	res, err := svc.CreateUnifiedClient(req, 0)
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	if err := svc.DeleteClientVpnAttachments(res.SubId, req.Name); err != nil {
		t.Fatalf("cascade delete: %v", err)
	}
	if ovpn, oc, l2tp := countModuleRows(t, "ghostrider"); ovpn+oc+l2tp != 0 {
		t.Fatalf("rows survived the delete (ovpn=%d oc=%d l2tp=%d)", ovpn, oc, l2tp)
	}

	req.SubId = "fixed7ghost00002"
	if _, err := svc.CreateUnifiedClient(req, 0); err != nil {
		t.Fatalf("re-create after full delete must succeed, got: %v", err)
	}
	if ovpn, _, _ := countModuleRows(t, "ghostrider"); ovpn != 1 {
		t.Fatalf("re-created openvpn rows = %d, want 1", ovpn)
	}
}
