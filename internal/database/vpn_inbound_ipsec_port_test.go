package database

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestMigrateVpnIPsecPortsRewriteZeroTo500 pins fixed13 class C-3's
// existing-rows handling: the startup migration rewrites IKEv2/L2TP
// registry rows stored with port 0 to 500 (the IKE port), leaves every
// other row untouched, and is idempotent.
func TestMigrateVpnIPsecPortsRewriteZeroTo500(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })
	db := GetDB()

	// Simulate pre-fixed13 stored state: both IPsec defaults at port 0,
	// plus an OpenVPN row at port 0 and an IPsec row carrying a
	// non-zero value — none of those three may be rewritten (only
	// ipsec port = 0 rows are).
	if err := db.Model(&model.VpnInbound{}).
		Where("kind IN ?", []string{model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP}).
		Update("port", 0).Error; err != nil {
		t.Fatalf("reset ipsec ports: %v", err)
	}
	ovpnZero := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "ovpn-zero", Port: 0, Enable: true}
	if err := db.Create(ovpnZero).Error; err != nil {
		t.Fatalf("seed openvpn port-0 row: %v", err)
	}
	ikeOdd := &model.VpnInbound{Kind: model.VpnInboundKindIKEv2, Name: "ike-odd", Port: 9999, Enable: true}
	if err := db.Create(ikeOdd).Error; err != nil {
		t.Fatalf("seed ikev2 non-zero row: %v", err)
	}

	portOf := func(id int) int {
		var row model.VpnInbound
		if err := db.First(&row, id).Error; err != nil {
			t.Fatalf("load inbound %d: %v", id, err)
		}
		return row.Port
	}
	defaultPort := func(kind string) int {
		var row model.VpnInbound
		if err := db.Where("kind = ? AND is_default = ?", kind, true).First(&row).Error; err != nil {
			t.Fatalf("load %s default: %v", kind, err)
		}
		return row.Port
	}

	for run := 1; run <= 2; run++ { // second run proves idempotency
		if err := migrateVpnDefaultInbounds(); err != nil {
			t.Fatalf("migrateVpnDefaultInbounds run %d: %v", run, err)
		}
		if got := defaultPort(model.VpnInboundKindIKEv2); got != 500 {
			t.Fatalf("run %d: ikev2 default port = %d, want 500", run, got)
		}
		if got := defaultPort(model.VpnInboundKindL2TP); got != 500 {
			t.Fatalf("run %d: l2tp default port = %d, want 500", run, got)
		}
		if got := portOf(ovpnZero.Id); got != 0 {
			t.Fatalf("run %d: openvpn port-0 row rewritten to %d, want untouched 0", run, got)
		}
		if got := portOf(ikeOdd.Id); got != 9999 {
			t.Fatalf("run %d: ikev2 non-zero row rewritten to %d, want untouched 9999", run, got)
		}
		if got := defaultPort(model.VpnInboundKindOpenVPN); got == 0 {
			t.Fatalf("run %d: openvpn default port must keep its real value, got 0", run)
		}
		if got := defaultPort(model.VpnInboundKindOpenConnect); got == 0 {
			t.Fatalf("run %d: openconnect default port must keep its real value, got 0", run)
		}
	}
}
