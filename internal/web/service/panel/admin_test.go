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

// TestResetAdminUsageDoesNotResetClientTraffic pins the admin-quota
// reset semantics: resetting an admin's quota must only re-baseline the
// admin's own used_bytes. Every owned client's counters (Xray,
// OpenVPN, L2TP/IKEv2 and OpenConnect) stay exactly as they were, the
// admin then accrues only traffic generated after the reset, and a
// reset for an admin who was not quota-limited must not re-enable
// clients that were disabled for other reasons.
func TestResetAdminUsageDoesNotResetClientTraffic(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	svc := &AdminService{}

	if err := db.Create(&model.User{
		Id: 4, Username: "quota-admin", Password: "x", RoleId: 2,
		Status: model.AdminStatusActive, DataLimit: 10000, UsedBytes: 3341,
	}).Error; err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	seed := []any{
		&model.ClientRecord{Email: "c4", SubID: "sub-c4", Enable: true, OwnerAdminId: 4},
		&xray.ClientTraffic{Email: "c4", Up: 100, Down: 200, Enable: true},
		&model.ClientRecord{Email: "c4-disabled", SubID: "sub-c4-disabled", Enable: false, OwnerAdminId: 4},
		&xray.ClientTraffic{Email: "c4-disabled", Up: 0, Down: 0, Enable: false},
		&model.OpenVPNUser{Name: "ov4", SubId: "sub-c4", OwnerAdminId: 4, Enable: true, Up: 10, Down: 20},
		&model.OpenVPNUser{Name: "ov4-disabled", SubId: "sub-ov4-disabled", OwnerAdminId: 4, Enable: false, Up: 0, Down: 0},
		&model.L2TPUser{Name: "l24", SubId: "sub-c4", OwnerAdminId: 4, Enable: true, Up: 1000, Down: 2000},
		&model.OpenConnectUser{Name: "oc4", SubId: "sub-c4", OwnerAdminId: 4, Enable: true, Up: 5, Down: 6},
	}
	for _, row := range seed {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}
	// Enable has a GORM default of true, so a false value in the seed
	// struct is omitted on insert; disable these rows explicitly.
	if err := db.Model(&model.ClientRecord{}).Where("email = ?", "c4-disabled").
		Update("enable", false).Error; err != nil {
		t.Fatalf("disable xray record: %v", err)
	}
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", "c4-disabled").
		Update("enable", false).Error; err != nil {
		t.Fatalf("disable xray traffic: %v", err)
	}
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "ov4-disabled").
		Update("enable", false).Error; err != nil {
		t.Fatalf("disable ovpn row: %v", err)
	}

	assertCounters := func(stage string, xrayUp, xrayDown, ovpnUp int64) {
		t.Helper()
		var ct xray.ClientTraffic
		if err := db.Where("email = ?", "c4").First(&ct).Error; err != nil {
			t.Fatalf("%s: read xray traffic: %v", stage, err)
		}
		if ct.Up != xrayUp || ct.Down != xrayDown {
			t.Fatalf("%s: xray counters = %d/%d, want %d/%d", stage, ct.Up, ct.Down, xrayUp, xrayDown)
		}
		var ov model.OpenVPNUser
		if err := db.Where("name = ?", "ov4").First(&ov).Error; err != nil {
			t.Fatalf("%s: read ovpn row: %v", stage, err)
		}
		if ov.Up != ovpnUp || ov.Down != 20 {
			t.Fatalf("%s: ovpn counters = %d/%d, want %d/20", stage, ov.Up, ov.Down, ovpnUp)
		}
		var l2 model.L2TPUser
		if err := db.Where("name = ?", "l24").First(&l2).Error; err != nil {
			t.Fatalf("%s: read l2tp row: %v", stage, err)
		}
		if l2.Up != 1000 || l2.Down != 2000 {
			t.Fatalf("%s: l2tp counters = %d/%d, want 1000/2000", stage, l2.Up, l2.Down)
		}
		var oc model.OpenConnectUser
		if err := db.Where("name = ?", "oc4").First(&oc).Error; err != nil {
			t.Fatalf("%s: read oc row: %v", stage, err)
		}
		if oc.Up != 5 || oc.Down != 6 {
			t.Fatalf("%s: oc counters = %d/%d, want 5/6", stage, oc.Up, oc.Down)
		}
	}
	adminUsed := func(stage string) int64 {
		t.Helper()
		var user model.User
		if err := db.Where("id = ?", 4).First(&user).Error; err != nil {
			t.Fatalf("%s: read admin: %v", stage, err)
		}
		return user.UsedBytes
	}

	if err := svc.ResetUsage(4); err != nil {
		t.Fatalf("ResetUsage: %v", err)
	}
	assertCounters("after reset", 100, 200, 10)
	if got := adminUsed("after reset"); got != 0 {
		t.Fatalf("admin used_bytes after reset = %d, want 0", got)
	}

	// The 5 s sweep and the admin views must not resurrect the
	// pre-reset aggregate from the untouched client counters.
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatalf("SyncAdminUsedBytes: %v", err)
	}
	if got := adminUsed("after sync"); got != 0 {
		t.Fatalf("admin used_bytes after sync = %d, want 0", got)
	}
	view, err := svc.Get(4)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if view.UsedBytes != 0 {
		t.Fatalf("admin view usedBytes = %d, want 0", view.UsedBytes)
	}
	rows, err := svc.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, row := range rows {
		if row.Id == 4 && row.UsedBytes != 0 {
			t.Fatalf("admin list usedBytes = %d, want 0", row.UsedBytes)
		}
	}

	// The admin was not quota-limited, so clients disabled for other
	// reasons must stay disabled.
	var disabledRecord model.ClientRecord
	if err := db.Where("email = ?", "c4-disabled").First(&disabledRecord).Error; err != nil {
		t.Fatalf("read disabled record: %v", err)
	}
	if disabledRecord.Enable {
		t.Fatal("reset re-enabled a manually disabled Xray client")
	}
	var disabledOVPN model.OpenVPNUser
	if err := db.Where("name = ?", "ov4-disabled").First(&disabledOVPN).Error; err != nil {
		t.Fatalf("read disabled ovpn row: %v", err)
	}
	if disabledOVPN.Enable {
		t.Fatal("reset re-enabled a manually disabled OpenVPN client")
	}

	// Only traffic generated after the reset counts against the quota.
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", "c4").
		Update("down", 260).Error; err != nil {
		t.Fatalf("add xray traffic: %v", err)
	}
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "ov4").
		Update("up", 50).Error; err != nil {
		t.Fatalf("add ovpn traffic: %v", err)
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatalf("SyncAdminUsedBytes after traffic: %v", err)
	}
	assertCounters("after new traffic", 100, 260, 50)
	if got := adminUsed("after new traffic"); got != 100 {
		t.Fatalf("admin used_bytes after new traffic = %d, want 100 (60 xray + 40 ovpn)", got)
	}

	// When the admin actually was quota-limited, the reset releases
	// the quota-disabled clients — still without touching counters.
	if err := db.Model(&model.User{}).Where("id = ?", 4).
		Update("data_limit", 50).Error; err != nil {
		t.Fatalf("lower data limit: %v", err)
	}
	if err := db.Model(&model.ClientRecord{}).Where("email = ?", "c4").
		Updates(map[string]any{"enable": false, "quota_disabled": true}).Error; err != nil {
		t.Fatalf("quota-disable xray record: %v", err)
	}
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "ov4").
		Updates(map[string]any{"enable": false, "quota_disabled": true}).Error; err != nil {
		t.Fatalf("quota-disable ovpn row: %v", err)
	}
	if err := svc.ResetUsage(4); err != nil {
		t.Fatalf("ResetUsage while limited: %v", err)
	}
	assertCounters("after limited reset", 100, 260, 50)
	if got := adminUsed("after limited reset"); got != 0 {
		t.Fatalf("admin used_bytes after limited reset = %d, want 0", got)
	}
	var releasedRecord model.ClientRecord
	if err := db.Where("email = ?", "c4").First(&releasedRecord).Error; err != nil {
		t.Fatalf("read released record: %v", err)
	}
	if !releasedRecord.Enable {
		t.Fatal("quota reset did not re-enable the quota-disabled Xray client")
	}
	var releasedOVPN model.OpenVPNUser
	if err := db.Where("name = ?", "ov4").First(&releasedOVPN).Error; err != nil {
		t.Fatalf("read released ovpn row: %v", err)
	}
	if !releasedOVPN.Enable {
		t.Fatal("quota reset did not re-enable the quota-disabled OpenVPN client")
	}
	// Manually disabled clients must stay disabled even when the reset
	// releases quota-disabled ones.
	var stillDisabledRecord model.ClientRecord
	if err := db.Where("email = ?", "c4-disabled").First(&stillDisabledRecord).Error; err != nil {
		t.Fatalf("read still-disabled record: %v", err)
	}
	if stillDisabledRecord.Enable {
		t.Fatal("limited reset re-enabled a manually disabled Xray client")
	}
	var stillDisabledOVPN model.OpenVPNUser
	if err := db.Where("name = ?", "ov4-disabled").First(&stillDisabledOVPN).Error; err != nil {
		t.Fatalf("read still-disabled ovpn row: %v", err)
	}
	if stillDisabledOVPN.Enable {
		t.Fatal("limited reset re-enabled a manually disabled OpenVPN client")
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatalf("SyncAdminUsedBytes after limited reset: %v", err)
	}
	if got := adminUsed("after limited sync"); got != 0 {
		t.Fatalf("admin used_bytes after limited sync = %d, want 0", got)
	}
}

// TestAdminQuotaUsedDoesNotRewindWhenClientCountersDrop pins the
// baseline adjustment behind the admin-quota reset: after a reset, a
// client-level traffic reset or a client deletion must not hand quota
// back or make the next traffic free. The admin's used_bytes only
// moves forward until the next deliberate admin-quota reset.
func TestAdminQuotaUsedDoesNotRewindWhenClientCountersDrop(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	svc := &AdminService{}

	if err := db.Create(&model.User{
		Id: 4, Username: "quota-admin", Password: "x", RoleId: 2,
		Status: model.AdminStatusActive, DataLimit: 10000, UsedBytes: 300,
	}).Error; err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	if err := db.Create(&model.ClientRecord{Email: "c4", SubID: "sub-c4", Enable: true, OwnerAdminId: 4}).Error; err != nil {
		t.Fatalf("seed record: %v", err)
	}
	if err := db.Create(&xray.ClientTraffic{Email: "c4", Up: 100, Down: 200, Enable: true}).Error; err != nil {
		t.Fatalf("seed traffic: %v", err)
	}
	adminUsed := func(stage string) int64 {
		t.Helper()
		var user model.User
		if err := db.Where("id = ?", 4).First(&user).Error; err != nil {
			t.Fatalf("%s: read admin: %v", stage, err)
		}
		return user.UsedBytes
	}
	syncAndWant := func(stage string, want int64) {
		t.Helper()
		if err := svc.SyncAdminUsedBytes(); err != nil {
			t.Fatalf("%s: SyncAdminUsedBytes: %v", stage, err)
		}
		if got := adminUsed(stage); got != want {
			t.Fatalf("%s: admin used_bytes = %d, want %d", stage, got, want)
		}
	}

	if err := svc.ResetUsage(4); err != nil {
		t.Fatalf("ResetUsage: %v", err)
	}
	syncAndWant("after admin reset", 0)

	// 50 bytes after the reset count.
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", "c4").
		Update("down", 250).Error; err != nil {
		t.Fatalf("add traffic: %v", err)
	}
	syncAndWant("after new traffic", 50)

	// Resetting the client's own counters must not refund the admin.
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", "c4").
		Updates(map[string]any{"up": 0, "down": 0}).Error; err != nil {
		t.Fatalf("reset client counters: %v", err)
	}
	syncAndWant("after client reset", 50)

	// And the next client traffic counts immediately, not after
	// refilling the pre-reset baseline.
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", "c4").
		Update("down", 10).Error; err != nil {
		t.Fatalf("add post-reset traffic: %v", err)
	}
	syncAndWant("after post-reset traffic", 60)

	// Deleting the client must not refund the admin either.
	if err := db.Where("email = ?", "c4").Delete(&model.ClientRecord{}).Error; err != nil {
		t.Fatalf("delete record: %v", err)
	}
	if err := db.Where("email = ?", "c4").Delete(&xray.ClientTraffic{}).Error; err != nil {
		t.Fatalf("delete traffic: %v", err)
	}
	syncAndWant("after client delete", 60)
}
