package sub

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestResolveModuleIdentityIgnoresModuleScopeOpenVPN pins the OpenVPN
// surface split at the subscription layer: a MODULE-scope OpenVPN user
// never folds into a subscription identity — not by sub_id, not by
// email — while an INBOUND-scope user with the same identity does.
func TestResolveModuleIdentityIgnoresModuleScopeOpenVPN(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	if err := db.Create(&model.OpenVPNUser{
		Name: "mod-only", Email: "mod@example.com", SubId: "sub-mod-only",
		Enable: true, Up: 111, Scope: model.VpnScopeModule,
	}).Error; err != nil {
		t.Fatal(err)
	}
	// A module-scope row sharing an identity with an inbound-scope row:
	// the identity must resolve to the inbound row only.
	if err := db.Create(&model.OpenVPNUser{
		Name: "mod-twin", Email: "shared@example.com", SubId: "sub-shared",
		Enable: true, Up: 222, Scope: model.VpnScopeModule,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.OpenVPNUser{
		Name: "inb-twin", Email: "shared@example.com", SubId: "sub-shared",
		Enable: true, Up: 333, Scope: model.VpnScopeInbound,
	}).Error; err != nil {
		t.Fatal(err)
	}

	id := resolveModuleIdentity("sub-mod-only", nil)
	if id.ovpn != nil {
		t.Fatalf("module-scope user must not fold into a subscription identity, got %+v", id.ovpn)
	}
	id = resolveModuleIdentity("unrelated", []string{"mod@example.com"})
	if id.ovpn != nil {
		t.Fatalf("module-scope user must not fold via email either, got %+v", id.ovpn)
	}
	id = resolveModuleIdentity("sub-shared", nil)
	if id.ovpn == nil || id.ovpn.Name != "inb-twin" {
		t.Fatalf("identity must resolve to the inbound-scope row, got %+v", id.ovpn)
	}
	up, _, _, _ := id.usage()
	if up != 333 {
		t.Fatalf("combined usage must count the inbound row only, got up=%d", up)
	}
}
