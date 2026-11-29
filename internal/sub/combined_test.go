package sub

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

const testGB = 1024 * 1024 * 1024

// TestFoldModuleUsageCombined: an identity with rows in two modules gets
// its module usage added to the Xray aggregate, the plan limit becomes the
// largest positive limit (never a sum of replicated module limits) and the
// expiry the earliest positive one.
func TestFoldModuleUsageCombined(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	if err := db.Create(&model.OpenConnectUser{
		Name: "oc-user", SubId: "sub-combined", Enable: true,
		Up: 100, Down: 200, TotalGB: 10, ExpiryTime: 5000,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.L2TPUser{
		Name: "l2-user", SubId: "sub-combined", Enable: true,
		Up: 300, Down: 400, TotalGB: 10, ExpiryTime: 6000,
	}).Error; err != nil {
		t.Fatal(err)
	}

	svc := &SubService{}
	base := xray.ClientTraffic{Up: 1000, Down: 1000, Total: 5 * testGB, ExpiryTime: 9000}
	got := svc.foldModuleUsage("sub-combined", nil, base)
	if got.Up != 1400 || got.Down != 1600 {
		t.Fatalf("module usage must be added, got up=%d down=%d", got.Up, got.Down)
	}
	if got.Total != 10*testGB {
		t.Fatalf("combined limit must be the plan value 10GB, got %d", got.Total)
	}
	if got.ExpiryTime != 5000 {
		t.Fatalf("combined expiry must be the earliest positive, got %d", got.ExpiryTime)
	}
}

// TestFoldModuleUsageNoModules: identities without module rows are passed
// through untouched (existing behaviour preserved).
func TestFoldModuleUsageNoModules(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := &SubService{}
	base := xray.ClientTraffic{Up: 7, Down: 8, Total: 3 * testGB, ExpiryTime: 1234}
	got := svc.foldModuleUsage("no-such-sub", []string{"nobody@example.com"}, base)
	if got != base {
		t.Fatalf("fold without module rows must be identity, got %+v want %+v", got, base)
	}
}

// TestResolveModuleIdentityByEmail: module rows also resolve through the
// identity's Xray client emails, like the OpenVPN lookup always did.
func TestResolveModuleIdentityByEmail(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	if err := db.Create(&model.OpenVPNUser{
		Name: "ovpn-user", Email: "person@example.com", Enable: true, Up: 42,
	}).Error; err != nil {
		t.Fatal(err)
	}
	id := resolveModuleIdentity("some-other-subid", []string{"person@example.com"})
	if !id.any() || id.ovpn == nil || id.ovpn.Name != "ovpn-user" {
		t.Fatalf("expected the OpenVPN row via email match, got %+v", id)
	}
	up, down, limit, expiry := id.usage()
	if up != 42 || down != 0 || limit != 0 || expiry != 0 {
		t.Fatalf("unexpected usage: up=%d down=%d limit=%d expiry=%d", up, down, limit, expiry)
	}
}
