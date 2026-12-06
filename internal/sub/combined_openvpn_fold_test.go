package sub

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// TestFoldModuleUsageOpenVPN is the subscription-side half of the
// Clients-list fold defect: the subscription fold DOES count an
// identity's OpenVPN counters (this passed before the clients-list
// fix and must keep passing — the clients list was the surface that
// dropped them).
func TestFoldModuleUsageOpenVPN(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	if err := db.Create(&model.OpenVPNUser{
		Name: "ovpn-user", SubId: "sub-ovpn-fold", Enable: true,
		Up: 3000, Down: 4000, TotalGB: 10,
	}).Error; err != nil {
		t.Fatal(err)
	}

	svc := &SubService{}
	base := xray.ClientTraffic{Up: 100, Down: 200, Total: 10 * testGB}
	got := svc.foldModuleUsage("sub-ovpn-fold", nil, base)
	if got.Up != 3100 || got.Down != 4200 {
		t.Fatalf("subscription fold must add OpenVPN usage, got up=%d down=%d, want 3100/4200", got.Up, got.Down)
	}
}
