package service

import (
	"fmt"
	"path/filepath"
	"testing"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// TestListUnifiedInboundsMergedShape verifies the aggregation read model
// behind the unified Inbounds page: both families appear in one list,
// every entry is kind-tagged, Xray rows carry protocol + client count,
// and VPN rows carry the registry fields (without the settings JSON,
// which holds module secrets).
func TestListUnifiedInboundsMergedShape(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	// One Xray inbound with two client stats rows.
	ib := &model.Inbound{
		UserId:   1,
		Remark:   "xray-main",
		Port:     443,
		Protocol: model.VLESS,
		Enable:   true,
		Settings: `{"clients":[]}`,
		Tag:      "in-443-tcp",
	}
	if err := db.Create(ib).Error; err != nil {
		t.Fatalf("create xray inbound: %v", err)
	}
	for _, email := range []string{"a@example.com", "b@example.com"} {
		if err := db.Create(&xray.ClientTraffic{InboundId: ib.Id, Email: email, Enable: true}).Error; err != nil {
			t.Fatalf("create client traffic: %v", err)
		}
	}

	// A second OpenVPN registry row on top of the migrated defaults.
	vpnSvc := NewVpnInboundService()
	extra := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "eu-west", Remark: "EU West",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24",
		RemoteHost: "eu.example.com", RemotePort: 1196, Enable: true,
		Settings: `{"authMode":"cert"}`,
	}
	if err := vpnSvc.CreateInbound(extra); err != nil {
		t.Fatalf("CreateInbound: %v", err)
	}

	svc := NewUnifiedInboundService()
	all := map[string]bool{
		model.VpnInboundKindOpenVPN:     true,
		model.VpnInboundKindOpenConnect: true,
		model.VpnInboundKindIKEv2:       true,
		model.VpnInboundKindL2TP:        true,
	}
	entries, err := svc.ListUnifiedInbounds(InboundAccessScope{All: true}, all)
	if err != nil {
		t.Fatalf("ListUnifiedInbounds: %v", err)
	}

	var xrayRows, vpnRows []UnifiedInboundEntry
	for _, e := range entries {
		switch e.Family {
		case "xray":
			xrayRows = append(xrayRows, e)
		case "vpn":
			vpnRows = append(vpnRows, e)
		default:
			t.Fatalf("entry with unknown family: %+v", e)
		}
	}

	if len(xrayRows) != 1 {
		t.Fatalf("want exactly 1 xray row, got %d (%v)", len(xrayRows), xrayRows)
	}
	xr := xrayRows[0]
	if xr.Kind != "xray" || xr.Id != ib.Id || xr.Remark != "xray-main" ||
		xr.Port != 443 || !xr.Enable || xr.Protocol != "vless" {
		t.Fatalf("xray row misprojected: %+v", xr)
	}
	if xr.ClientCount != 2 {
		t.Fatalf("xray row client count: want 2, got %d", xr.ClientCount)
	}

	// The migration seeds one default per VPN kind; plus the extra row.
	if len(vpnRows) != 5 {
		t.Fatalf("want 5 vpn rows (4 defaults + extra), got %d (%v)", len(vpnRows), vpnRows)
	}
	kindsSeen := map[string]int{}
	var extraRow *UnifiedInboundEntry
	defaults := 0
	for i := range vpnRows {
		row := &vpnRows[i]
		kindsSeen[row.Kind]++
		if row.IsDefault {
			defaults++
		}
		if row.Name == "eu-west" {
			extraRow = row
		}
	}
	for _, kind := range []string{
		model.VpnInboundKindOpenVPN, model.VpnInboundKindOpenConnect,
		model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP,
	} {
		if kindsSeen[kind] == 0 {
			t.Fatalf("no rows for kind %s in %v", kind, vpnRows)
		}
	}
	if defaults != 4 {
		t.Fatalf("want 4 default vpn rows flagged, got %d", defaults)
	}
	if extraRow == nil {
		t.Fatalf("extra openvpn row missing from %v", vpnRows)
	}
	if extraRow.Kind != model.VpnInboundKindOpenVPN || extraRow.Remark != "EU West" ||
		extraRow.Port != 1196 || extraRow.Proto != "udp" ||
		extraRow.Subnet != "10.9.0.0/24" || extraRow.RemoteHost != "eu.example.com" ||
		extraRow.RemotePort != 1196 || !extraRow.Enable || extraRow.IsDefault {
		t.Fatalf("vpn row registry fields misprojected: %+v", extraRow)
	}
}

// TestListUnifiedInboundsVpnStats pins the per-row client count and
// traffic aggregation for VPN rows: a user with an empty entitlement
// counts toward the kind's default inbound, an explicitly entitled
// user counts toward the named inbound(s) only, a user entitled to
// two inbounds of a kind counts in both, and an L2TP user lands on
// both IPsec defaults. Traffic is baseline-relative: users seeded
// with lifetime counters and no baselines (the pre-baseline-table
// state) read zero on the first pass (self-heal), and only usage
// accrued afterwards shows — distributed across the rows exactly
// like the counters were under the old full-counter semantics.
func TestListUnifiedInboundsVpnStats(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	vpnSvc := NewVpnInboundService()
	ovpnDefault, err := vpnSvc.DefaultInbound(model.VpnInboundKindOpenVPN)
	if err != nil || ovpnDefault == nil {
		t.Fatalf("openvpn default inbound: %v (%v)", ovpnDefault, err)
	}
	extra := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "eu-west", Remark: "EU West",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
	}
	if err := vpnSvc.CreateInbound(extra); err != nil {
		t.Fatalf("CreateInbound(extra): %v", err)
	}

	ovpnUsers := []model.OpenVPNUser{
		// Legacy row: empty entitlement -> default inbound only.
		{Name: "legacy", Enable: true, Up: 100, Down: 200},
		// Explicit entitlement -> the extra inbound only.
		{Name: "explicit", Enable: true, Up: 10, Down: 20,
			InboundIds: model.FormatInboundIds([]int{extra.Id})},
		// Entitled to both -> counted with full counters in both rows.
		{Name: "both", Enable: true, Up: 1000, Down: 2000,
			InboundIds: model.FormatInboundIds([]int{ovpnDefault.Id, extra.Id})},
	}
	for i := range ovpnUsers {
		if err := db.Create(&ovpnUsers[i]).Error; err != nil {
			t.Fatalf("create openvpn user %s: %v", ovpnUsers[i].Name, err)
		}
	}
	if err := db.Create(&model.OpenConnectUser{
		Name: "oc-legacy", Enable: true, Up: 7, Down: 8,
	}).Error; err != nil {
		t.Fatalf("create openconnect user: %v", err)
	}
	if err := db.Create(&model.L2TPUser{
		Name: "ipsec-legacy", Enable: true, Up: 50, Down: 60,
	}).Error; err != nil {
		t.Fatalf("create l2tp user: %v", err)
	}

	svc := NewUnifiedInboundService()
	all := map[string]bool{
		model.VpnInboundKindOpenVPN:     true,
		model.VpnInboundKindOpenConnect: true,
		model.VpnInboundKindIKEv2:       true,
		model.VpnInboundKindL2TP:        true,
	}
	list := func() map[string]UnifiedInboundEntry {
		entries, err := svc.ListUnifiedInbounds(InboundAccessScope{All: true}, all)
		if err != nil {
			t.Fatalf("ListUnifiedInbounds: %v", err)
		}
		byKindId := map[string]UnifiedInboundEntry{}
		for _, e := range entries {
			if e.Family == "vpn" {
				byKindId[e.Kind+"/"+e.Name] = e
			}
		}
		return byKindId
	}
	check := func(byKindId map[string]UnifiedInboundEntry, key string, wantCount int, wantUp, wantDown int64) {
		t.Helper()
		e, ok := byKindId[key]
		if !ok {
			t.Fatalf("vpn row %s missing", key)
		}
		if e.ClientCount != wantCount || e.Up != wantUp || e.Down != wantDown {
			t.Fatalf("vpn row %s: want count=%d up=%d down=%d, got count=%d up=%d down=%d",
				key, wantCount, wantUp, wantDown, e.ClientCount, e.Up, e.Down)
		}
	}

	ocDefault, err := vpnSvc.DefaultInbound(model.VpnInboundKindOpenConnect)
	if err != nil || ocDefault == nil {
		t.Fatalf("openconnect default inbound: %v (%v)", ocDefault, err)
	}
	ikeDefault, err := vpnSvc.DefaultInbound(model.VpnInboundKindIKEv2)
	if err != nil || ikeDefault == nil {
		t.Fatalf("ikev2 default inbound: %v (%v)", ikeDefault, err)
	}
	l2tpDefault, err := vpnSvc.DefaultInbound(model.VpnInboundKindL2TP)
	if err != nil || l2tpDefault == nil {
		t.Fatalf("l2tp default inbound: %v (%v)", l2tpDefault, err)
	}

	// First pass: the seeded lifetime counters are baselined away
	// (self-heal) — counts are as ever, traffic reads zero everywhere.
	first := list()
	check(first, "openvpn/"+ovpnDefault.Name, 2, 0, 0)
	check(first, "openvpn/eu-west", 2, 0, 0)
	check(first, "openconnect/"+ocDefault.Name, 1, 0, 0)
	check(first, "ikev2/"+ikeDefault.Name, 1, 0, 0)
	check(first, "l2tp/"+l2tpDefault.Name, 1, 0, 0)

	// Every user now accrues exactly their seeded amounts again; the
	// second pass must show the same distribution the old full-counter
	// aggregation produced.
	bump := func(modelPtr any, name string, up, down int64) {
		t.Helper()
		if err := db.Model(modelPtr).Where("name = ?", name).
			Updates(map[string]any{"up": gorm.Expr("up + ?", up), "down": gorm.Expr("down + ?", down)}).Error; err != nil {
			t.Fatalf("bump %s: %v", name, err)
		}
	}
	bump(&model.OpenVPNUser{}, "legacy", 100, 200)
	bump(&model.OpenVPNUser{}, "explicit", 10, 20)
	bump(&model.OpenVPNUser{}, "both", 1000, 2000)
	bump(&model.OpenConnectUser{}, "oc-legacy", 7, 8)
	bump(&model.L2TPUser{}, "ipsec-legacy", 50, 60)

	second := list()
	// OpenVPN default: legacy (100/200) + both (1000/2000).
	check(second, "openvpn/"+ovpnDefault.Name, 2, 1100, 2200)
	// OpenVPN extra: explicit (10/20) + both (1000/2000).
	check(second, "openvpn/eu-west", 2, 1010, 2020)
	// OpenConnect default: the one legacy user.
	check(second, "openconnect/"+ocDefault.Name, 1, 7, 8)
	// The L2TP user counts toward both IPsec defaults.
	check(second, "ikev2/"+ikeDefault.Name, 1, 50, 60)
	check(second, "l2tp/"+l2tpDefault.Name, 1, 50, 60)
}

// TestListUnifiedInboundsVisibility verifies the per-kind gate: kinds the
// caller may not read are absent, and a nil map yields Xray rows only.
func TestListUnifiedInboundsVisibility(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	svc := NewUnifiedInboundService()

	entries, err := svc.ListUnifiedInbounds(InboundAccessScope{All: true}, nil)
	if err != nil {
		t.Fatalf("ListUnifiedInbounds(nil): %v", err)
	}
	for _, e := range entries {
		if e.Family != "xray" {
			t.Fatalf("nil visibility must yield no vpn rows, got %+v", e)
		}
	}

	onlyOC := map[string]bool{model.VpnInboundKindOpenConnect: true}
	entries, err = svc.ListUnifiedInbounds(InboundAccessScope{All: true}, onlyOC)
	if err != nil {
		t.Fatalf("ListUnifiedInbounds(onlyOC): %v", err)
	}
	vpnCount := 0
	for _, e := range entries {
		if e.Family == "vpn" {
			vpnCount++
			if e.Kind != model.VpnInboundKindOpenConnect {
				t.Fatalf("visibility leak: got kind %s", e.Kind)
			}
		}
	}
	if vpnCount != 1 {
		t.Fatalf("want exactly the openconnect default row, got %d", vpnCount)
	}
}

// TestListUnifiedInboundsEffectiveSubnet pins F4: the IPsec rows in the
// unified list must show the EFFECTIVE subnet, not the raw registry
// value — the stored Subnet is usually empty (the pool lives in the
// l2tp_subnet module setting), which rendered as "-" while the status
// API reported the real pool. A row with an explicit Subnet wins.
func TestListUnifiedInboundsEffectiveSubnet(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	if err := db.Create(&model.Setting{Key: "l2tp_subnet", Value: "10.12.0.0/24"}).Error; err != nil {
		t.Fatalf("seed l2tp_subnet setting: %v", err)
	}

	svc := NewUnifiedInboundService()
	all := map[string]bool{
		model.VpnInboundKindOpenVPN:     true,
		model.VpnInboundKindOpenConnect: true,
		model.VpnInboundKindIKEv2:       true,
		model.VpnInboundKindL2TP:        true,
	}
	listByKey := func() map[string]UnifiedInboundEntry {
		t.Helper()
		entries, err := svc.ListUnifiedInbounds(InboundAccessScope{All: true}, all)
		if err != nil {
			t.Fatalf("ListUnifiedInbounds: %v", err)
		}
		byKey := map[string]UnifiedInboundEntry{}
		for _, e := range entries {
			if e.Family == "vpn" {
				byKey[e.Kind+"/"+e.Name] = e
			}
		}
		return byKey
	}
	// The seeded L2TP default has no stored subnet: the module setting
	// is the effective pool.
	var l2tpDefault model.VpnInbound
	if err := db.Where("kind = ? AND is_default = ?", model.VpnInboundKindL2TP, true).First(&l2tpDefault).Error; err != nil {
		t.Fatalf("l2tp default row: %v", err)
	}
	byKey := listByKey()
	if got := byKey["l2tp/"+l2tpDefault.Name].Subnet; got != "10.12.0.0/24" {
		t.Fatalf("l2tp default subnet = %q, want 10.12.0.0/24 (module setting)", got)
	}
	// The seeded IKEv2 default resolves to its own pool, never the
	// L2TP pool.
	var ikev2Default model.VpnInbound
	if err := db.Where("kind = ? AND is_default = ?", model.VpnInboundKindIKEv2, true).First(&ikev2Default).Error; err != nil {
		t.Fatalf("ikev2 default row: %v", err)
	}
	if got := byKey["ikev2/"+ikev2Default.Name].Subnet; got != "10.13.0.0/24" {
		t.Fatalf("ikev2 default subnet = %q, want 10.13.0.0/24 (resolved pool)", got)
	}
	// An explicit row Subnet wins over the setting (only one L2TP
	// inbound exists per host, so the default row itself is updated).
	if err := db.Model(&model.VpnInbound{}).Where("id = ?", l2tpDefault.Id).
		Update("subnet", "10.20.0.0/24").Error; err != nil {
		t.Fatalf("set explicit l2tp subnet: %v", err)
	}
	if got := listByKey()["l2tp/"+l2tpDefault.Name].Subnet; got != "10.20.0.0/24" {
		t.Fatalf("l2tp explicit subnet = %q, want 10.20.0.0/24 (row wins)", got)
	}
}

// TestEffectiveVpnInboundSubnet pins the helper directly: nil is
// empty, OpenVPN/OpenConnect rows pass their stored Subnet through,
// L2TP falls back to the module setting, IKEv2 to its resolved pool.
func TestEffectiveVpnInboundSubnet(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	if err := db.Create(&model.Setting{Key: "l2tp_subnet", Value: "10.12.0.0/24"}).Error; err != nil {
		t.Fatalf("seed l2tp_subnet setting: %v", err)
	}
	if got := EffectiveVpnInboundSubnet(nil); got != "" {
		t.Fatalf("nil inbound subnet = %q, want empty", got)
	}
	ovpn := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Subnet: "10.8.0.0/24"}
	if got := EffectiveVpnInboundSubnet(ovpn); got != "10.8.0.0/24" {
		t.Fatalf("openvpn subnet = %q, want stored 10.8.0.0/24", got)
	}
	l2tp := &model.VpnInbound{Kind: model.VpnInboundKindL2TP}
	if got := EffectiveVpnInboundSubnet(l2tp); got != "10.12.0.0/24" {
		t.Fatalf("l2tp subnet = %q, want 10.12.0.0/24 (module setting)", got)
	}
	l2tpExplicit := &model.VpnInbound{Kind: model.VpnInboundKindL2TP, Subnet: "10.20.0.0/24"}
	if got := EffectiveVpnInboundSubnet(l2tpExplicit); got != "10.20.0.0/24" {
		t.Fatalf("l2tp explicit subnet = %q, want 10.20.0.0/24 (row wins)", got)
	}
	ikev2 := &model.VpnInbound{Kind: model.VpnInboundKindIKEv2}
	if got := EffectiveVpnInboundSubnet(ikev2); got != "10.13.0.0/24" {
		t.Fatalf("ikev2 subnet = %q, want 10.13.0.0/24 (resolved pool)", got)
	}
}

// TestListUnifiedInboundsGlobalIdOrder pins main's ordering invariant for
// the merged list: globally id ASC across families, a disabled
// inbound-scope row included, module-scope OpenVPN rows excluded.
func TestListUnifiedInboundsGlobalIdOrder(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	// Drop the migration-seeded defaults so explicit ids are free.
	if err := db.Where("1 = 1").Delete(&model.VpnInbound{}).Error; err != nil {
		t.Fatalf("clear seeded vpn inbounds: %v", err)
	}

	// Xray rows with ids 1 and 3.
	for _, id := range []int{1, 3} {
		ib := &model.Inbound{
			Id: id, UserId: 1, Remark: "xray",
			Port: 8000 + id, Protocol: model.VLESS, Enable: true,
			Settings: `{"clients":[]}`, Tag: fmt.Sprintf("in-%d", id),
		}
		if err := db.Create(ib).Error; err != nil {
			t.Fatalf("create xray inbound %d: %v", id, err)
		}
	}

	// VPN rows: kind-grouped pre-sort order would be l2tp 28, openvpn
	// 26 (default first), 2, 4, 27 — the global sort must undo that.
	vpnRows := []model.VpnInbound{
		{Id: 28, Kind: model.VpnInboundKindL2TP, Name: "l2tp-one", Port: 1701, Enable: true},
		{Id: 26, Kind: model.VpnInboundKindOpenVPN, Name: "ovpn-default", Port: 1194, Proto: "udp", Enable: true, IsDefault: true, Scope: model.VpnScopeInbound},
		{Id: 2, Kind: model.VpnInboundKindOpenVPN, Name: "clash-id", Port: 1197, Enable: true, Scope: model.VpnScopeInbound},
		{Id: 4, Kind: model.VpnInboundKindOpenVPN, Name: "low-id", Port: 1196, Enable: true, Scope: model.VpnScopeInbound},
		{Id: 27, Kind: model.VpnInboundKindOpenVPN, Name: "disabled-one", Port: 1195, Enable: false, Scope: model.VpnScopeInbound},
		// Module-scope row: must NOT appear in the unified list.
		{Id: 30, Kind: model.VpnInboundKindOpenVPN, Name: "module-row", Port: 1198, Enable: true, Scope: model.VpnScopeModule},
	}
	for i := range vpnRows {
		if err := db.Create(&vpnRows[i]).Error; err != nil {
			t.Fatalf("create vpn inbound %+v: %v", vpnRows[i], err)
		}
	}

	svc := NewUnifiedInboundService()
	all := map[string]bool{
		model.VpnInboundKindOpenVPN:     true,
		model.VpnInboundKindOpenConnect: true,
		model.VpnInboundKindIKEv2:       true,
		model.VpnInboundKindL2TP:        true,
	}
	entries, err := svc.ListUnifiedInbounds(InboundAccessScope{All: true}, all)
	if err != nil {
		t.Fatalf("ListUnifiedInbounds: %v", err)
	}

	want := []struct {
		family string
		kind   string
		id     int
	}{
		{"xray", "xray", 1},
		{"vpn", model.VpnInboundKindOpenVPN, 2},
		{"xray", "xray", 3},
		{"vpn", model.VpnInboundKindOpenVPN, 4},
		{"vpn", model.VpnInboundKindOpenVPN, 26},
		{"vpn", model.VpnInboundKindOpenVPN, 27},
		{"vpn", model.VpnInboundKindL2TP, 28},
	}
	if len(entries) != len(want) {
		t.Fatalf("want %d entries, got %d (%v)", len(want), len(entries), entries)
	}
	for i, w := range want {
		if entries[i].Family != w.family || entries[i].Kind != w.kind || entries[i].Id != w.id {
			t.Fatalf("entry %d: want %+v, got %+v (full list %v)", i, w, entries[i], entries)
		}
	}
}
