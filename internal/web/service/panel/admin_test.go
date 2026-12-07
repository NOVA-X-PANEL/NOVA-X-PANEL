package panel

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// TestAdminUsageByOwnerIncludesModuleTraffic pins F2: the per-admin
// usage aggregate must count the L2TP (shared IKEv2/L2TP row) and
// OpenConnect module counters alongside the Xray and OpenVPN ones,
// so the SyncAdminUsedBytes sweep enforces an admin's data limit no
// matter which protocol the traffic came over.
func TestAdminUsageByOwnerIncludesModuleTraffic(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	// Admin 4 owns one client of each kind; admin 7 owns one L2TP
	// client. Owner 0 rows must never be attributed.
	if err := db.Create(&model.ClientRecord{Email: "c4", SubID: "sub-c4", Enable: true, OwnerAdminId: 4}).Error; err != nil {
		t.Fatalf("seed record: %v", err)
	}
	if err := db.Create(&xray.ClientTraffic{Email: "c4", Up: 100, Down: 200, Enable: true}).Error; err != nil {
		t.Fatalf("seed xray traffic: %v", err)
	}
	if err := db.Create(&model.OpenVPNUser{Name: "ov4", SubId: "sub-c4", OwnerAdminId: 4, Enable: true, Up: 10, Down: 20}).Error; err != nil {
		t.Fatalf("seed ovpn row: %v", err)
	}
	if err := db.Create(&model.L2TPUser{Name: "l24", SubId: "sub-c4", OwnerAdminId: 4, Enable: true, Up: 1000, Down: 2000}).Error; err != nil {
		t.Fatalf("seed l2tp row: %v", err)
	}
	if err := db.Create(&model.OpenConnectUser{Name: "oc4", SubId: "sub-c4", OwnerAdminId: 4, Enable: true, Up: 5, Down: 6}).Error; err != nil {
		t.Fatalf("seed oc row: %v", err)
	}
	if err := db.Create(&model.L2TPUser{Name: "l27", SubId: "sub-c7", OwnerAdminId: 7, Enable: true, Up: 50, Down: 50}).Error; err != nil {
		t.Fatalf("seed l2tp row 7: %v", err)
	}
	if err := db.Create(&model.L2TPUser{Name: "l20", SubId: "sub-c0", OwnerAdminId: 0, Enable: true, Up: 9999, Down: 9999}).Error; err != nil {
		t.Fatalf("seed ownerless row: %v", err)
	}

	used, counts, err := adminUsageByOwner(db)
	if err != nil {
		t.Fatalf("adminUsageByOwner: %v", err)
	}
	// Admin 4: xray 300 + ovpn 30 + l2tp 3000 + oc 11 = 3341, 4 clients.
	if used[4] != 3341 {
		t.Fatalf("used[4] = %d, want 3341 (xray 300 + ovpn 30 + l2tp 3000 + oc 11)", used[4])
	}
	if counts[4] != 4 {
		t.Fatalf("counts[4] = %d, want 4", counts[4])
	}
	// Admin 7: l2tp 100, 1 client.
	if used[7] != 100 || counts[7] != 1 {
		t.Fatalf("used[7]/counts[7] = %d/%d, want 100/1", used[7], counts[7])
	}
	if _, ok := used[0]; ok {
		t.Fatal("owner 0 must never appear in the aggregate")
	}
}
