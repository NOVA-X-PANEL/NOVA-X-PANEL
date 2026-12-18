package service

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// The OpenVPN surface split: the legacy module section and the unified
// Inbounds/Clients surfaces own disjoint scopes of the vpn_inbounds
// registry and the open_vpn_users table. These tests pin the isolation
// in both directions.

// TestOpenVPNScopeRegistryIsolation pins the registry-level split:
// per-scope lists, per-scope defaults, scope-checked id resolution, and
// the runtime-name reservation.
func TestOpenVPNScopeRegistryIsolation(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()

	// The migration's OpenVPN default belongs to the inbound scope.
	inboundDefault, err := svc.DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeInbound)
	if err != nil || inboundDefault == nil {
		t.Fatalf("inbound-scope default: %v (%v)", inboundDefault, err)
	}
	if inboundDefault.Name != "server" || inboundDefault.Scope != model.VpnScopeInbound {
		t.Fatalf("unexpected inbound default: %+v", inboundDefault)
	}
	// No module-scope rows exist yet.
	if def, err := svc.DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeModule); err != nil || def != nil {
		t.Fatalf("module default must not exist yet: %v (%v)", def, err)
	}
	if rows, err := svc.ListInboundsScoped(model.VpnInboundKindOpenVPN, model.VpnScopeModule); err != nil || len(rows) != 0 {
		t.Fatalf("module list must be empty, got %d rows (%v)", len(rows), err)
	}

	// Create the module scope's first inbound: it becomes the MODULE
	// default without disturbing the inbound default.
	modIB := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "modone", Remark: "Module one",
		Port: 1199, Proto: "tcp", Subnet: "198.18.11.0/24", Enable: true,
		Scope: model.VpnScopeModule, Settings: `{"authMode":"userpass"}`,
	}
	if err := svc.CreateInbound(modIB); err != nil {
		t.Fatalf("CreateInbound(module): %v", err)
	}
	if !modIB.IsDefault {
		t.Fatal("first module-scope inbound must become the module default")
	}
	if def, _ := svc.DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeModule); def == nil || def.Id != modIB.Id {
		t.Fatalf("module default must be modone, got %+v", def)
	}
	if def, _ := svc.DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeInbound); def == nil || def.Id != inboundDefault.Id {
		t.Fatalf("inbound default must be unchanged, got %+v", def)
	}

	// Lists are disjoint.
	inRows, _ := svc.ListInboundsScoped(model.VpnInboundKindOpenVPN, model.VpnScopeInbound)
	modRows, _ := svc.ListInboundsScoped(model.VpnInboundKindOpenVPN, model.VpnScopeModule)
	if len(inRows) != 1 || inRows[0].Id != inboundDefault.Id {
		t.Fatalf("inbound list must contain only the inbound default: %+v", inRows)
	}
	if len(modRows) != 1 || modRows[0].Id != modIB.Id {
		t.Fatalf("module list must contain only modone: %+v", modRows)
	}

	// Id resolution is scope-checked in both directions.
	if _, err := svc.GetInboundScoped(modIB.Id, model.VpnScopeInbound); err == nil {
		t.Fatal("inbound surface must not resolve a module-scope inbound by id")
	}
	if _, err := svc.GetInboundScoped(inboundDefault.Id, model.VpnScopeModule); err == nil {
		t.Fatal("module surface must not resolve an inbound-scope inbound by id")
	}
	// Ref resolution falls back to the CALLER's scope default, never to
	// the other scope's rows.
	if got, err := svc.ResolveInboundByRefScoped(model.VpnInboundKindOpenVPN, "modone", model.VpnScopeInbound); err != nil || got.Id != inboundDefault.Id {
		t.Fatalf("inbound ref resolution must not see modone: %+v (%v)", got, err)
	}
	if got, err := svc.ResolveInboundByRefScoped(model.VpnInboundKindOpenVPN, "modone", model.VpnScopeModule); err != nil || got.Id != modIB.Id {
		t.Fatalf("module ref resolution must find modone: %+v (%v)", got, err)
	}

	// Moving the inbound default must not move the module default.
	second := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "second", Port: 1196,
		Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
	}
	if err := svc.CreateInbound(second); err != nil {
		t.Fatalf("CreateInbound(second): %v", err)
	}
	if second.Scope != model.VpnScopeInbound {
		t.Fatalf("unscoped create must land in the inbound scope, got %q", second.Scope)
	}
	if err := svc.SetDefaultInbound(second.Id); err != nil {
		t.Fatalf("SetDefaultInbound: %v", err)
	}
	if def, _ := svc.DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeInbound); def == nil || def.Id != second.Id {
		t.Fatalf("inbound default must move to second, got %+v", def)
	}
	if def, _ := svc.DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeModule); def == nil || def.Id != modIB.Id {
		t.Fatalf("module default must stay modone, got %+v", def)
	}

	// The module runtime namespace is reserved: an inbound-scope row
	// may not claim a "mod-" name, and names stay globally unique.
	reserved := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "mod-two", Port: 1201}
	if err := svc.CreateInbound(reserved); err == nil {
		t.Fatal("inbound-scope name with the module runtime prefix must be rejected")
	}
	dupMod := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "server", Port: 1202, Scope: model.VpnScopeModule}
	if err := svc.CreateInbound(dupMod); err == nil {
		t.Fatal("a module-scope row may not reuse the inbound scope's name")
	}

	// Deleting from one scope leaves the other scope's rows alone.
	temp := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "temp", Port: 1203,
		Proto: "udp", Subnet: "10.14.0.0/24", Enable: true,
	}
	if err := svc.CreateInbound(temp); err != nil {
		t.Fatalf("CreateInbound(temp): %v", err)
	}
	if err := svc.DeleteInbound(temp.Id); err != nil {
		t.Fatalf("DeleteInbound(temp): %v", err)
	}
	if _, err := svc.GetInbound(modIB.Id); err != nil {
		t.Fatalf("module row must survive an inbound-side delete: %v", err)
	}
}

// TestOpenVPNModuleDefaultBootstrap pins the module side's lazy
// bootstrap: it creates its OWN default (never adopting the inbound
// scope's "server"), disabled when its port is already served, and it
// is idempotent.
func TestOpenVPNModuleDefaultBootstrap(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewOpenVPNService()

	def, err := svc.ensureModuleDefaultInbound()
	if err != nil {
		t.Fatalf("ensureModuleDefaultInbound: %v", err)
	}
	if def == nil {
		t.Fatal("module default must be created")
	}
	if def.Scope != model.VpnScopeModule || !def.IsDefault {
		t.Fatalf("module default must be module-scoped and default: %+v", def)
	}
	// "server" is taken by the inbound scope, so the module default
	// takes the fallback name; port 1194/tcp is served by the enabled
	// inbound default, so the module default starts disabled.
	if def.Name != "module" {
		t.Fatalf("module default name must fall back to \"module\", got %q", def.Name)
	}
	if def.Enable {
		t.Fatal("module default must be created disabled while the inbound scope serves its port")
	}
	again, err := svc.ensureModuleDefaultInbound()
	if err != nil || again == nil || again.Id != def.Id {
		t.Fatalf("bootstrap must be idempotent: %+v (%v)", again, err)
	}
	// The inbound scope's default is untouched and still enabled.
	inDef, err := NewVpnInboundService().DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeInbound)
	if err != nil || inDef == nil || inDef.Name != "server" || !inDef.Enable {
		t.Fatalf("inbound default must be untouched: %+v (%v)", inDef, err)
	}
}

// TestOpenVPNScopeUserIsolation pins the user-level split across the
// unified surfaces and the module status view.
func TestOpenVPNScopeUserIsolation(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	vpnSvc := NewVpnInboundService()

	inboundDefault, _ := vpnSvc.DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeInbound)
	moduleDefault, err := NewOpenVPNService().ensureModuleDefaultInbound()
	if err != nil || moduleDefault == nil {
		t.Fatalf("module default: %v (%v)", moduleDefault, err)
	}

	users := []model.OpenVPNUser{
		{Name: "inb-user", Enable: true, Up: 100, Down: 200, SubId: "sub-inb",
			Scope: model.VpnScopeInbound, InboundIds: model.FormatInboundIds([]int{inboundDefault.Id})},
		{Name: "mod-user", Enable: true, Up: 300, Down: 400, SubId: "sub-mod",
			Scope: model.VpnScopeModule, InboundIds: model.FormatInboundIds([]int{moduleDefault.Id})},
		// A module user with an empty entitlement resolves to the
		// MODULE default, never to the inbound one.
		{Name: "mod-legacy", Enable: true, Up: 500, Down: 600, Scope: model.VpnScopeModule},
	}
	for i := range users {
		if err := db.Create(&users[i]).Error; err != nil {
			t.Fatalf("create user %s: %v", users[i].Name, err)
		}
	}

	// The Clients-page registry contains only the inbound-scope user.
	rows, err := loadModuleUserRows(db)
	if err != nil {
		t.Fatalf("loadModuleUserRows: %v", err)
	}
	for _, r := range rows {
		if r.Kind == "openvpn" && r.Name != "inb-user" {
			t.Fatalf("module-scope user %q leaked into the clients registry", r.Name)
		}
	}
	foundInb := false
	for _, r := range rows {
		if r.Kind == "openvpn" && r.Name == "inb-user" {
			foundInb = true
		}
	}
	if !foundInb {
		t.Fatal("inbound-scope user missing from the clients registry")
	}

	// Identity folding picks the inbound-scope row even when a
	// module-scope row shares the identity's sub_id.
	twin := &model.OpenVPNUser{Name: "mod-twin", Enable: true, SubId: "sub-inb", Scope: model.VpnScopeModule}
	if err := db.Create(twin).Error; err != nil {
		t.Fatalf("create twin: %v", err)
	}
	ovpn, _, _ := moduleRowsForIdentity("sub-inb", "")
	if ovpn == nil || ovpn.Name != "inb-user" {
		t.Fatalf("identity folding must return the inbound-scope row, got %+v", ovpn)
	}

	// The unified inbounds list: module rows are absent and the stats
	// count only inbound-scope users. Row traffic is
	// baseline-relative: the seeded lifetime counters are baselined
	// away on the first pass, so isolation is asserted on the traffic
	// accrued afterwards — bump both scopes' users by distinct
	// amounts and the inbound row must show inb-user's delta only.
	listUnified := func() []UnifiedInboundEntry {
		entries, err := NewUnifiedInboundService().ListUnifiedInbounds(InboundAccessScope{All: true}, map[string]bool{
			model.VpnInboundKindOpenVPN: true,
		})
		if err != nil {
			t.Fatalf("ListUnifiedInbounds: %v", err)
		}
		return entries
	}
	_ = listUnified() // first pass: baselines initialise (self-heal)
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "inb-user").
		Updates(map[string]any{"up": 200, "down": 400}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "mod-user").
		Updates(map[string]any{"up": 1299, "down": 1399}).Error; err != nil {
		t.Fatal(err)
	}
	for _, e := range listUnified() {
		if e.Family == "vpn" && e.Kind == model.VpnInboundKindOpenVPN {
			if e.Name == moduleDefault.Name {
				t.Fatal("module-scope inbound leaked into the unified list")
			}
			if e.Id == inboundDefault.Id {
				if e.ClientCount != 1 {
					t.Fatalf("inbound default must count only inb-user, got %d", e.ClientCount)
				}
				if e.Up != 100 || e.Down != 200 {
					t.Fatalf("inbound default traffic must be inb-user's accrued delta only, got up=%d down=%d", e.Up, e.Down)
				}
			}
		}
	}

	// The module status view lists only module-scope clients and only
	// module-scope inbounds.
	status, err := NewOpenVPNService().GetStatus()
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	names := map[string]bool{}
	for _, cl := range status.Clients {
		names[cl.Name] = true
	}
	if names["inb-user"] {
		t.Fatal("inbound-scope client leaked into the module status")
	}
	if !names["mod-user"] || !names["mod-legacy"] || !names["mod-twin"] {
		t.Fatalf("module status must list its own clients, got %v", names)
	}
	for _, ib := range status.Inbounds {
		if ib.EffectiveScope() != model.VpnScopeModule {
			t.Fatalf("module status must list only module inbounds, got %+v", ib)
		}
	}
}

// TestOpenVPNScopeRuntimeNamespacing pins the on-disk separation: the
// module scope's daemons/configs live under the "mod-" namespace, the
// inbound scope's "server" keeps the exact legacy layout, and rendered
// configs reference their own scope's files.
func TestOpenVPNScopeRuntimeNamespacing(t *testing.T) {
	inboundServer := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "server", IsDefault: true,
		Scope: model.VpnScopeInbound, Port: 1194, Proto: "tcp", Subnet: "10.8.0.0/24",
	}
	moduleServer := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "server", IsDefault: true,
		Scope: model.VpnScopeModule, Port: 1194, Proto: "tcp", Subnet: "10.8.0.0/24",
	}
	if got := ovpnRuntimeName(inboundServer); got != "server" {
		t.Fatalf("inbound runtime name: %q", got)
	}
	if got := ovpnRuntimeName(moduleServer); got != "mod-server" {
		t.Fatalf("module runtime name: %q", got)
	}
	rtIn := ovpnInboundRuntime(inboundServer)
	if rtIn.ConfPath != defaultServerConf || rtIn.Unit != "openvpn-server@server" || rtIn.MgmtPort != 7505 {
		t.Fatalf("inbound server must keep the legacy layout: %+v", rtIn)
	}
	rtMod := ovpnInboundRuntime(moduleServer)
	if !strings.HasSuffix(rtMod.ConfPath, "mod-server.conf") || rtMod.Unit != "openvpn-server@mod-server" {
		t.Fatalf("module server must use its own namespace: %+v", rtMod)
	}
	if rtMod.CcdDir == rtIn.CcdDir || rtMod.MgmtAddr == rtIn.MgmtAddr {
		t.Fatal("module and inbound runtimes must not share CCD dir or management socket")
	}
	conf := RenderOpenVPNServerConfig(moduleServer, OvpnInboundSettings{AuthMode: "userpass"})
	if !strings.Contains(conf, "cert /etc/openvpn/server/mod-server.crt") {
		t.Fatal("module config must reference the module scope's own server cert")
	}
	if strings.Contains(conf, "cert /etc/openvpn/server/server.crt") {
		t.Fatal("module config must not reference the inbound scope's server cert")
	}
}

// TestOpenVPNAddClientWithSubIgnoresModuleRows pins the unified create
// path: an existing MODULE-scope row with the same identity is never
// adopted/refreshed by AddClientWithSub, while an INBOUND-scope row is
// refreshed as before.
func TestOpenVPNAddClientWithSubIgnoresModuleRows(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	modRow := &model.OpenVPNUser{
		Name: "mod-bob", Email: "bob@example.com", Enable: true, TotalGB: 5,
		Scope: model.VpnScopeModule, SubId: "sub-bob-mod",
	}
	if err := db.Create(modRow).Error; err != nil {
		t.Fatalf("create module row: %v", err)
	}
	// Make the create tail fail fast and deterministically: with no
	// usable easy-rsa PKI present, AddClientWithSub stops at the
	// stack-readiness gate (errOpenVPNStackNotInstalled — client
	// operations never install implicitly). What matters is that the
	// module row was NOT treated as the existing user along the way (a
	// refresh would have succeeded and rewritten it).
	if err := db.Create(&model.Setting{Key: "openvpn_server_port", Value: "1194"}).Error; err != nil {
		t.Fatalf("seed setting: %v", err)
	}
	if err := db.Create(&model.Inbound{
		Remark: "port blocker", Enable: true, Port: 1194, Protocol: model.VLESS,
		Settings: "{}", StreamSettings: "{}", Sniffing: "{}",
	}).Error; err != nil {
		t.Fatalf("seed xray inbound: %v", err)
	}
	svc := NewOpenVPNService()
	if err := svc.AddClientWithSub("bob_new", "pw", 99, 0, 0, "sub-bob-new", "bob@example.com"); err == nil {
		t.Fatal("AddClientWithSub must fail at the auto-install guard in this sandbox")
	}
	var after model.OpenVPNUser
	if err := db.First(&after, modRow.Id).Error; err != nil {
		t.Fatal(err)
	}
	if after.TotalGB != 5 || after.SubId != "sub-bob-mod" || after.Name != "mod-bob" {
		t.Fatalf("module row must not be refreshed by the unified create path: %+v", after)
	}
	var inboundCount int64
	if err := db.Model(&model.OpenVPNUser{}).
		Where("email = ? AND scope = ?", "bob@example.com", model.VpnScopeInbound).
		Count(&inboundCount).Error; err != nil {
		t.Fatal(err)
	}
	if inboundCount != 0 {
		t.Fatal("no inbound-scope row may be silently created from the module identity")
	}

	// The inbound-scope refresh path still works.
	inRow := &model.OpenVPNUser{
		Name: "inb-bob", Email: "inb@example.com", Enable: false, TotalGB: 1,
		Scope: model.VpnScopeInbound, SubId: "sub-inb-bob",
	}
	if err := db.Create(inRow).Error; err != nil {
		t.Fatalf("create inbound row: %v", err)
	}
	if err := svc.AddClientWithSub("inb-bob", "pw2", 42, 0, 0, "sub-inb-bob", "inb@example.com"); err != nil {
		t.Fatalf("inbound refresh must succeed without cert machinery: %v", err)
	}
	var afterIn model.OpenVPNUser
	if err := db.First(&afterIn, inRow.Id).Error; err != nil {
		t.Fatal(err)
	}
	if afterIn.TotalGB != 42 || !afterIn.Enable {
		t.Fatalf("inbound row must be refreshed: %+v", afterIn)
	}
}

func TestOpenVPNModuleRestartNeverStartsInboundScopeOrSilentlySkips(t *testing.T) {
	module := model.VpnInbound{Id: 2, Name: "module", Scope: model.VpnScopeModule, Port: 1194, Proto: "tcp"}
	inbound := model.VpnInbound{Id: 1, Name: "server", Scope: model.VpnScopeInbound, Port: 1194, Proto: "tcp", Enable: true}
	if _, err := openVPNModuleRestartTargets(&module, []model.VpnInbound{inbound, module}); err == nil {
		t.Fatal("expected a port conflict instead of success without starting anything")
	}
	module.Port = 1195
	targets, err := openVPNModuleRestartTargets(&module, []model.VpnInbound{inbound, module})
	if err != nil || len(targets) != 1 || targets[0].Id != module.Id || targets[0].Enable {
		t.Fatalf("explicit start must pick the disabled module default, got %+v: %v", targets, err)
	}
	if _, err := openVPNModuleRestartTargets(nil, []model.VpnInbound{inbound}); err == nil {
		t.Fatal("missing module config must not start an inbound-scope daemon or report success")
	}
}
