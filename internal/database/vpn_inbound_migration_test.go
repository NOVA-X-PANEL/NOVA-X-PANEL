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

	// Reset to the pre-upgrade state: no inbound rows at all.
	if err := db.Exec("DELETE FROM vpn_inbounds").Error; err != nil {
		t.Fatalf("clear vpn_inbounds: %v", err)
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
