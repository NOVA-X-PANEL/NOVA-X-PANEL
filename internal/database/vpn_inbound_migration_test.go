package database

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestMigrateVpnDefaultInboundsPreservesParameters simulates an upgrade
// from the single-instance modules: live module settings and existing users
// are in place, no vpn_inbounds rows exist yet. The migration must create
// one default inbound per kind carrying the live parameters and assign
// every existing user to it — without touching anything else.
func TestMigrateVpnDefaultInboundsPreservesParameters(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	db := GetDB()

	// Reset to the pre-upgrade state: no inbound rows at all, and no
	// initialisation markers — a pre-multi-inbound build never wrote
	// the vpn_bootstrapped_* settings, so they are part of the state
	// being simulated away.
	if err := db.Exec("DELETE FROM vpn_inbounds").Error; err != nil {
		t.Fatalf("clear vpn_inbounds: %v", err)
	}
	if err := db.Exec("DELETE FROM settings WHERE key LIKE 'vpn_bootstrapped_%'").Error; err != nil {
		t.Fatalf("clear bootstrapped markers: %v", err)
	}

	settings := map[string]string{
		"openvpn_server_port":           "1195",
		"openvpn_proto":                 "udp",
		"openvpn_remote_host":           "ovpn.example.com",
		"openvpn_remote_port":           "443",
		"openconnect_tcp_port":          "4443",
		"openconnect_udp_port":          "4443",
		"openconnect_subnet":            "10.99.0.0/24",
		"openconnect_remote_host":       "oc.example.com",
		"openconnect_camouflage_secret": "camo-secret",
		"l2tp_psk":                      "live-psk-123",
		"l2tp_subnet":                   "10.55.0.0/24",
		"l2tp_dns1":                     "1.1.1.1",
		"l2tp_remote_host":              "ipsec.example.com",
	}
	for k, v := range settings {
		if err := db.Create(&model.Setting{Key: k, Value: v}).Error; err != nil {
			t.Fatalf("seed setting %s: %v", k, err)
		}
	}
	ovpnUser := &model.OpenVPNUser{Name: "ovpn-alice", Password: "pw"}
	if err := db.Create(ovpnUser).Error; err != nil {
		t.Fatal(err)
	}
	ocUser := &model.OpenConnectUser{Name: "oc-bob", Password: "pw"}
	if err := db.Create(ocUser).Error; err != nil {
		t.Fatal(err)
	}
	l2tpUser := &model.L2TPUser{Name: "ipsec-carol", Password: "pw"}
	if err := db.Create(l2tpUser).Error; err != nil {
		t.Fatal(err)
	}

	if err := migrateVpnDefaultInbounds(); err != nil {
		t.Fatalf("migrateVpnDefaultInbounds: %v", err)
	}

	var inbounds []model.VpnInbound
	if err := db.Order("kind").Find(&inbounds).Error; err != nil {
		t.Fatal(err)
	}
	if len(inbounds) != 4 {
		t.Fatalf("expected 4 default inbounds, got %d: %+v", len(inbounds), inbounds)
	}
	byKind := map[string]model.VpnInbound{}
	for _, ib := range inbounds {
		if !ib.IsDefault {
			t.Fatalf("inbound %+v must be default", ib)
		}
		byKind[ib.Kind] = ib
	}

	ovpn := byKind[model.VpnInboundKindOpenVPN]
	if ovpn.Name != "server" || ovpn.Port != 1195 || ovpn.Proto != "udp" ||
		ovpn.RemoteHost != "ovpn.example.com" || ovpn.RemotePort != 443 ||
		ovpn.Subnet != "10.8.0.0/24" {
		t.Fatalf("openvpn default inbound lost live parameters: %+v", ovpn)
	}
	var ovpnSettings map[string]any
	if err := json.Unmarshal([]byte(ovpn.Settings), &ovpnSettings); err != nil {
		t.Fatalf("openvpn settings JSON: %v", err)
	}
	if ovpnSettings["authMode"] != "userpass" {
		t.Fatalf("openvpn default authMode must preserve the legacy userpass mode, got %v", ovpnSettings["authMode"])
	}

	oc := byKind[model.VpnInboundKindOpenConnect]
	if oc.Port != 4443 || oc.Subnet != "10.99.0.0/24" || oc.RemoteHost != "oc.example.com" {
		t.Fatalf("openconnect default inbound lost live parameters: %+v", oc)
	}
	var ocSettings map[string]any
	if err := json.Unmarshal([]byte(oc.Settings), &ocSettings); err != nil {
		t.Fatalf("openconnect settings JSON: %v", err)
	}
	if ocSettings["camouflageSecret"] != "camo-secret" || ocSettings["cookieTimeout"] != float64(300) {
		t.Fatalf("openconnect settings lost live parameters: %v", ocSettings)
	}

	l2tp := byKind[model.VpnInboundKindL2TP]
	if l2tp.Subnet != "10.55.0.0/24" || l2tp.RemoteHost != "ipsec.example.com" {
		t.Fatalf("l2tp default inbound lost live parameters: %+v", l2tp)
	}
	var l2tpSettings map[string]any
	if err := json.Unmarshal([]byte(l2tp.Settings), &l2tpSettings); err != nil {
		t.Fatalf("l2tp settings JSON: %v", err)
	}
	if l2tpSettings["psk"] != "live-psk-123" || l2tpSettings["dns1"] != "1.1.1.1" {
		t.Fatalf("l2tp settings lost the live PSK/DNS: %v", l2tpSettings)
	}

	// Users assigned to the defaults.
	var gotOvpn model.OpenVPNUser
	if err := db.First(&gotOvpn, ovpnUser.Id).Error; err != nil {
		t.Fatal(err)
	}
	if ids := model.ParseInboundIds(gotOvpn.InboundIds); len(ids) != 1 || ids[0] != ovpn.Id {
		t.Fatalf("openvpn user must be assigned to the default inbound, got %q", gotOvpn.InboundIds)
	}
	var gotOc model.OpenConnectUser
	if err := db.First(&gotOc, ocUser.Id).Error; err != nil {
		t.Fatal(err)
	}
	if ids := model.ParseInboundIds(gotOc.InboundIds); len(ids) != 1 || ids[0] != oc.Id {
		t.Fatalf("openconnect user must be assigned to the default inbound, got %q", gotOc.InboundIds)
	}
	var gotL2tp model.L2TPUser
	if err := db.First(&gotL2tp, l2tpUser.Id).Error; err != nil {
		t.Fatal(err)
	}
	ike := byKind[model.VpnInboundKindIKEv2]
	if ids := model.ParseInboundIds(gotL2tp.InboundIds); len(ids) != 2 ||
		!model.InboundIdsContain(ids, ike.Id) || !model.InboundIdsContain(ids, l2tp.Id) {
		t.Fatalf("l2tp user must be assigned to IKEv2 + L2TP defaults, got %q", gotL2tp.InboundIds)
	}

	// Idempotent: a second run changes nothing.
	if err := migrateVpnDefaultInbounds(); err != nil {
		t.Fatalf("second migrateVpnDefaultInbounds: %v", err)
	}
	var count int64
	if err := db.Model(&model.VpnInbound{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 4 {
		t.Fatalf("migration must be idempotent, got %d inbounds after two runs", count)
	}
}

// TestMigrateVpnDeletedKindsStayDeleted: once a kind has been
// initialised, an admin deleting every inbound of the kind must survive
// restarts — the migration pass (which runs on every boot) must not
// resurrect defaults for OpenConnect / IKEv2 / L2TP. OpenVPN's own
// default is untouched by the deletions and must remain.
func TestMigrateVpnDeletedKindsStayDeleted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	db := GetDB()

	// InitDB's first pass created one default per kind.
	var before int64
	if err := db.Model(&model.VpnInbound{}).Count(&before).Error; err != nil {
		t.Fatal(err)
	}
	if before != 4 {
		t.Fatalf("want 4 defaults after InitDB, got %d", before)
	}

	// The admin deletes every OpenConnect / IKEv2 / L2TP inbound.
	if err := db.Exec("DELETE FROM vpn_inbounds WHERE kind <> ?", model.VpnInboundKindOpenVPN).Error; err != nil {
		t.Fatalf("delete non-openvpn inbounds: %v", err)
	}

	// A restart re-runs the migration: nothing may come back.
	if err := migrateVpnDefaultInbounds(); err != nil {
		t.Fatalf("migrateVpnDefaultInbounds: %v", err)
	}
	var rows []model.VpnInbound
	if err := db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Kind != model.VpnInboundKindOpenVPN {
		t.Fatalf("deleted kinds must stay deleted, got %+v", rows)
	}
	// And a second restart changes nothing either.
	if err := migrateVpnDefaultInbounds(); err != nil {
		t.Fatalf("second migrateVpnDefaultInbounds: %v", err)
	}
	if err := db.Model(&model.VpnInbound{}).Count(&before).Error; err != nil {
		t.Fatal(err)
	}
	if before != 1 {
		t.Fatalf("want exactly 1 inbound after two restarts, got %d", before)
	}
}

// TestMigrateVpnMarkersUpgradeFromObservedRegistry: a database written
// by a marker-less build (defaults exist, no vpn_bootstrapped_* keys)
// must be recognised as initialised on the first pass of the new build —
// markers are persisted from the observed registry — so that a delete
// performed afterwards sticks.
func TestMigrateVpnMarkersUpgradeFromObservedRegistry(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	db := GetDB()

	var ocBefore model.VpnInbound
	if err := db.Where("kind = ?", model.VpnInboundKindOpenConnect).First(&ocBefore).Error; err != nil {
		t.Fatal(err)
	}
	// Simulate the marker-less build: drop every marker key.
	if err := db.Exec("DELETE FROM settings WHERE key LIKE 'vpn_bootstrapped_%'").Error; err != nil {
		t.Fatalf("clear markers: %v", err)
	}

	if err := migrateVpnDefaultInbounds(); err != nil {
		t.Fatalf("migrateVpnDefaultInbounds: %v", err)
	}
	// The observed default is untouched and the marker is now set.
	var ocAfter model.VpnInbound
	if err := db.Where("kind = ?", model.VpnInboundKindOpenConnect).First(&ocAfter).Error; err != nil {
		t.Fatal(err)
	}
	if ocAfter.Id != ocBefore.Id {
		t.Fatalf("observed default must not be recreated, id changed %d -> %d", ocBefore.Id, ocAfter.Id)
	}
	if v, ok := vpnSettingValue(VpnBootstrappedSettingKey(model.VpnInboundKindOpenConnect)); !ok || v != "1" {
		t.Fatalf("openconnect marker must be persisted after observation, got %q (ok=%v)", v, ok)
	}

	// Now the admin deletes the kind's only inbound; the next restart
	// must honour the delete.
	if err := db.Delete(&model.VpnInbound{}, ocBefore.Id).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateVpnDefaultInbounds(); err != nil {
		t.Fatalf("migrateVpnDefaultInbounds after delete: %v", err)
	}
	var count int64
	if err := db.Model(&model.VpnInbound{}).Where("kind = ?", model.VpnInboundKindOpenConnect).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("deleted openconnect inbound must stay deleted, got %d rows", count)
	}
}

// TestMigrateVpnAssignedUsersMarkKindInitialized: a marker-less
// database whose OpenConnect inbounds were all deleted while a user
// still carries an assigned entitlement (the dangling-ids state a real
// panel reaches after deletes) counts as initialised — the kind must
// not be resurrected either.
func TestMigrateVpnAssignedUsersMarkKindInitialized(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	db := GetDB()

	if err := db.Exec("DELETE FROM settings WHERE key LIKE 'vpn_bootstrapped_%'").Error; err != nil {
		t.Fatalf("clear markers: %v", err)
	}
	if err := db.Exec("DELETE FROM vpn_inbounds WHERE kind = ?", model.VpnInboundKindOpenConnect).Error; err != nil {
		t.Fatalf("delete openconnect inbounds: %v", err)
	}
	// A user whose entitlement still names a (now deleted) inbound —
	// the footprint of the multi-inbound system having run.
	orphan := &model.OpenConnectUser{Name: "oc-orphan", Password: "pw", InboundIds: "[999]"}
	if err := db.Create(orphan).Error; err != nil {
		t.Fatal(err)
	}

	if err := migrateVpnDefaultInbounds(); err != nil {
		t.Fatalf("migrateVpnDefaultInbounds: %v", err)
	}
	var count int64
	if err := db.Model(&model.VpnInbound{}).Where("kind = ?", model.VpnInboundKindOpenConnect).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("kind with assigned users is initialised: want no recreated openconnect inbound, got %d", count)
	}
	if v, ok := vpnSettingValue(VpnBootstrappedSettingKey(model.VpnInboundKindOpenConnect)); !ok || v != "1" {
		t.Fatalf("openconnect marker must be persisted after observation, got %q (ok=%v)", v, ok)
	}
}

// TestMigrateVpnDefaultInboundsFallbacks checks the zero-config path: with
// no module settings at all the defaults still carry the modules' built-in
// parameters (OpenVPN 1194, the legacy subnets).
func TestMigrateVpnDefaultInboundsFallbacks(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	db := GetDB()
	// InitDB already ran the migration once with empty settings.
	var ovpn model.VpnInbound
	if err := db.Where("kind = ?", model.VpnInboundKindOpenVPN).First(&ovpn).Error; err != nil {
		t.Fatalf("default openvpn inbound must exist after InitDB: %v", err)
	}
	if ovpn.Port != 1194 || ovpn.Subnet != "10.8.0.0/24" || !ovpn.IsDefault {
		t.Fatalf("unexpected fallback openvpn inbound: %+v", ovpn)
	}
}
