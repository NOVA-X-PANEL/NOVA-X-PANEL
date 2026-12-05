package database

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestMigrateVpnScopeBackfillAssignsInboundScope simulates a pre-split
// database: OpenVPN registry rows and users carry no scope yet. The
// migration must assign them to the INBOUND scope (they were created for
// the unified system), assign unassigned inbound-scope users to the
// inbound scope's default, and leave explicitly module-scoped rows and
// other kinds' rows exactly as they are. A second run must be a no-op.
func TestMigrateVpnScopeBackfillAssignsInboundScope(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	db := GetDB()

	// Reset to the pre-split state: no registry rows, no users.
	if err := db.Exec("DELETE FROM vpn_inbounds").Error; err != nil {
		t.Fatalf("clear vpn_inbounds: %v", err)
	}
	if err := db.Exec("DELETE FROM open_vpn_users").Error; err != nil {
		t.Fatalf("clear open_vpn_users: %v", err)
	}

	// A pre-split OpenVPN default (no scope) and a pre-split user.
	legacy := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "server", Remark: "Default",
		Port: 1194, Proto: "tcp", Subnet: "10.8.0.0/24", Enable: true, IsDefault: true,
	}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatalf("create legacy inbound: %v", err)
	}
	// A row that already belongs to the module scope (written by a
	// newer binary before a downgrade, say) must survive untouched.
	moduleRow := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "module", Remark: "Module",
		Port: 1197, Proto: "tcp", Subnet: "10.13.0.0/24", Enable: false,
		IsDefault: true, Scope: model.VpnScopeModule,
	}
	if err := db.Create(moduleRow).Error; err != nil {
		t.Fatalf("create module inbound: %v", err)
	}
	// Another kind's row: scopes do not exist for it.
	ocRow := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenConnect, Name: "default", Enable: true, IsDefault: true,
	}
	if err := db.Create(ocRow).Error; err != nil {
		t.Fatalf("create openconnect inbound: %v", err)
	}

	legacyUser := &model.OpenVPNUser{Name: "legacy-user", Password: "pw"}
	if err := db.Create(legacyUser).Error; err != nil {
		t.Fatalf("create legacy user: %v", err)
	}
	moduleUser := &model.OpenVPNUser{Name: "module-user", Password: "pw", Scope: model.VpnScopeModule}
	if err := db.Create(moduleUser).Error; err != nil {
		t.Fatalf("create module user: %v", err)
	}

	if err := migrateVpnDefaultInbounds(); err != nil {
		t.Fatalf("migrateVpnDefaultInbounds: %v", err)
	}

	var gotLegacy model.VpnInbound
	if err := db.First(&gotLegacy, legacy.Id).Error; err != nil {
		t.Fatal(err)
	}
	if gotLegacy.Scope != model.VpnScopeInbound {
		t.Fatalf("pre-split openvpn inbound must be assigned the inbound scope, got %q", gotLegacy.Scope)
	}
	var gotModule model.VpnInbound
	if err := db.First(&gotModule, moduleRow.Id).Error; err != nil {
		t.Fatal(err)
	}
	if gotModule.Scope != model.VpnScopeModule || !gotModule.IsDefault {
		t.Fatalf("module-scope row must be untouched, got scope=%q default=%v", gotModule.Scope, gotModule.IsDefault)
	}
	var gotOC model.VpnInbound
	if err := db.First(&gotOC, ocRow.Id).Error; err != nil {
		t.Fatal(err)
	}
	if gotOC.Scope != "" {
		t.Fatalf("other kinds must not gain a scope, got %q", gotOC.Scope)
	}

	var gotUser model.OpenVPNUser
	if err := db.First(&gotUser, legacyUser.Id).Error; err != nil {
		t.Fatal(err)
	}
	if gotUser.Scope != model.VpnScopeInbound {
		t.Fatalf("pre-split user must be assigned the inbound scope, got %q", gotUser.Scope)
	}
	if ids := model.ParseInboundIds(gotUser.InboundIds); len(ids) != 1 || ids[0] != legacy.Id {
		t.Fatalf("inbound-scope user must be assigned to the inbound default %d, got %q", legacy.Id, gotUser.InboundIds)
	}
	var gotModuleUser model.OpenVPNUser
	if err := db.First(&gotModuleUser, moduleUser.Id).Error; err != nil {
		t.Fatal(err)
	}
	if gotModuleUser.Scope != model.VpnScopeModule || gotModuleUser.InboundIds != "" {
		t.Fatalf("module user must be untouched, got scope=%q inboundIds=%q", gotModuleUser.Scope, gotModuleUser.InboundIds)
	}

	// Exactly one inbound-scope OpenVPN default exists (the module
	// scope's own default coexists with it), and a re-run changes
	// nothing.
	var inboundDefaults int64
	if err := db.Model(&model.VpnInbound{}).
		Where("kind = ? AND is_default = ? AND scope = ?", model.VpnInboundKindOpenVPN, true, model.VpnScopeInbound).
		Count(&inboundDefaults).Error; err != nil {
		t.Fatal(err)
	}
	if inboundDefaults != 1 {
		t.Fatalf("want exactly 1 inbound-scope openvpn default, got %d", inboundDefaults)
	}
	if err := migrateVpnDefaultInbounds(); err != nil {
		t.Fatalf("second migrateVpnDefaultInbounds: %v", err)
	}
	var total int64
	if err := db.Model(&model.VpnInbound{}).Where("kind = ?", model.VpnInboundKindOpenVPN).Count(&total).Error; err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("migration must be idempotent: want 2 openvpn rows, got %d", total)
	}
}
