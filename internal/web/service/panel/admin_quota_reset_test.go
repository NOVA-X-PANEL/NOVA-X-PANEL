package panel

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	core "github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"

	"gorm.io/gorm"
)

// Admin-quota reset matrix (v2.10.14 lifetime/watermark model):
// resetting an admin's quota must zero only the admin's counter, keep
// every client's historical counters byte-for-byte, count only
// post-reset traffic, never refund on client reset/delete, disable
// clients over the limit, and re-activate only quota-disabled clients.

func setupQuotaResetDB(t *testing.T) *gorm.DB {
	t.Helper()
	dbDir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", dbDir)
	dbtest.InitDB(t, filepath.Join(dbDir, "x-ui.db"))
	return database.GetDB()
}

func seedQuotaAdmin(t *testing.T, db *gorm.DB, username string, limit int64) *model.User {
	t.Helper()
	var role model.AdminRole
	if err := db.Where("slug = ?", model.AdminRoleSlugAdministrator).First(&role).Error; err != nil {
		t.Fatalf("administrator role: %v", err)
	}
	admin := &model.User{
		Username:    username,
		Password:    "x",
		RoleId:      role.Id,
		Status:      model.AdminStatusActive,
		DataLimit:   limit,
		UsageSeeded: true,
	}
	if err := db.Create(admin).Error; err != nil {
		t.Fatalf("create admin: %v", err)
	}
	return admin
}

func seedXrayClient(t *testing.T, db *gorm.DB, adminID int, email string, up, down int64, enable bool) *model.ClientRecord {
	t.Helper()
	rec := &model.ClientRecord{Email: email, SubID: "sub-" + email, Enable: enable, OwnerAdminId: int64(adminID)}
	if err := db.Create(rec).Error; err != nil {
		t.Fatalf("create client record %s: %v", email, err)
	}
	// enable has gorm default:true, which swallows an explicit false on
	// insert; set the intended state explicitly.
	if err := db.Model(&model.ClientRecord{}).Where("id = ?", rec.Id).
		Update("enable", enable).Error; err != nil {
		t.Fatalf("set client enable %s: %v", email, err)
	}
	rec.Enable = enable
	if err := db.Create(&xray.ClientTraffic{Email: email, Up: up, Down: down, Enable: enable}).Error; err != nil {
		t.Fatalf("create client traffic %s: %v", email, err)
	}
	return rec
}

func seedOVPNUser(t *testing.T, db *gorm.DB, adminID int, name string, up, down int64, enable bool) {
	t.Helper()
	u := &model.OpenVPNUser{Name: name, Enable: enable, Up: up, Down: down, OwnerAdminId: adminID}
	if err := db.Create(u).Error; err != nil {
		t.Fatalf("create openvpn user %s: %v", name, err)
	}
	if err := db.Model(&model.OpenVPNUser{}).Where("id = ?", u.Id).
		Update("enable", enable).Error; err != nil {
		t.Fatalf("set openvpn enable %s: %v", name, err)
	}
}

func adminUsed(t *testing.T, db *gorm.DB, id int) (used, lifetime int64) {
	t.Helper()
	var u model.User
	if err := db.Where("id = ?", id).First(&u).Error; err != nil {
		t.Fatalf("read admin %d: %v", id, err)
	}
	return u.UsedBytes, u.LifetimeUsedBytes
}

func xrayCounters(t *testing.T, db *gorm.DB, email string) (up, down int64, enable, quotaDisabled bool) {
	t.Helper()
	var ct xray.ClientTraffic
	if err := db.Where("email = ?", email).First(&ct).Error; err != nil {
		t.Fatalf("read traffic %s: %v", email, err)
	}
	var rec model.ClientRecord
	if err := db.Where("email = ?", email).First(&rec).Error; err != nil {
		t.Fatalf("read record %s: %v", email, err)
	}
	return ct.Up, ct.Down, rec.Enable, rec.QuotaDisabled
}

func ovpnState(t *testing.T, db *gorm.DB, name string) (up, down int64, enable, quotaDisabled bool) {
	t.Helper()
	var u model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&u).Error; err != nil {
		t.Fatalf("read openvpn user %s: %v", name, err)
	}
	return u.Up, u.Down, u.Enable, u.QuotaDisabled
}

func TestAdminQuotaResetKeepsClientCounters(t *testing.T) {
	db := setupQuotaResetDB(t)
	svc := &AdminService{}
	admin := seedQuotaAdmin(t, db, "quota-admin", 1000)

	seedXrayClient(t, db, admin.Id, "c1", 100, 200, true)            // 300
	seedXrayClient(t, db, admin.Id, "c-manual", 50, 50, false)       // 100, manually disabled
	delRec := seedXrayClient(t, db, admin.Id, "c-del", 20, 20, true) // 40, deleted later
	seedOVPNUser(t, db, admin.Id, "ov1", 100, 100, true)             // 200
	seedOVPNUser(t, db, admin.Id, "ov-manual", 10, 10, false)        // 20, manually disabled
	// total historical = 660

	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if used, lifetime := adminUsed(t, db, admin.Id); used != 660 || lifetime != 660 {
		t.Fatalf("after sync used/lifetime = %d/%d, want 660/660", used, lifetime)
	}

	// Reset the admin quota: admin counter zeroes, client counters frozen.
	if err := svc.ResetUsage(admin.Id); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if used, lifetime := adminUsed(t, db, admin.Id); used != 0 || lifetime != 0 {
		t.Fatalf("after reset used/lifetime = %d/%d, want 0/0", used, lifetime)
	}
	if up, down, enable, _ := xrayCounters(t, db, "c1"); up != 100 || down != 200 || !enable {
		t.Fatalf("c1 after reset = %d/%d enable=%v, want 100/200 true", up, down, enable)
	}
	if up, down, enable, _ := xrayCounters(t, db, "c-manual"); up != 50 || down != 50 || enable {
		t.Fatalf("c-manual after reset = %d/%d enable=%v, want 50/50 false", up, down, enable)
	}
	if up, down, enable, _ := ovpnState(t, db, "ov1"); up != 100 || down != 100 || !enable {
		t.Fatalf("ov1 after reset = %d/%d enable=%v, want 100/100 true", up, down, enable)
	}
	if up, down, enable, _ := ovpnState(t, db, "ov-manual"); up != 10 || down != 10 || enable {
		t.Fatalf("ov-manual after reset = %d/%d enable=%v, want 10/10 false", up, down, enable)
	}

	// A sync after the reset must not resurrect pre-reset traffic.
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatalf("sync after reset: %v", err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 0 {
		t.Fatalf("sync after reset used = %d, want 0", used)
	}

	// Only post-reset traffic counts.
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", "c1").
		Updates(map[string]any{"up": 130, "down": 220}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "ov1").
		Update("up", 110).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatalf("sync post-reset traffic: %v", err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 60 {
		t.Fatalf("post-reset traffic used = %d, want 60 (50 xray + 10 openvpn)", used)
	}

	// Client-level traffic reset does not refund the admin quota.
	if _, err := (&core.ClientService{}).BulkResetTraffic(&core.InboundService{}, []string{"c1"}); err != nil {
		t.Fatalf("client reset: %v", err)
	}
	if up, down, _, _ := xrayCounters(t, db, "c1"); up != 0 || down != 0 {
		t.Fatalf("c1 counters after client reset = %d/%d, want 0/0", up, down)
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatalf("sync after client reset: %v", err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 60 {
		t.Fatalf("client reset refunded quota: used = %d, want 60", used)
	}
	// Fresh traffic on the reset client counts again.
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", "c1").
		Update("down", 5).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatal(err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 65 {
		t.Fatalf("after fresh traffic used = %d, want 65", used)
	}

	// Deleting a client does not refund the admin quota.
	if _, err := (&core.ClientService{}).Delete(&core.InboundService{}, delRec.Id, false); err != nil {
		t.Fatalf("delete client: %v", err)
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatal(err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 65 {
		t.Fatalf("client delete refunded quota: used = %d, want 65", used)
	}

	// Deleting an OpenVPN user does not refund either (flush + row delete,
	// the same accounting DeleteClient performs before removing the row).
	core.FlushOpenVPNUserUsage(db, "ov-manual")
	if err := db.Where("name = ?", "ov-manual").Delete(&model.OpenVPNUser{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatal(err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 65 {
		t.Fatalf("openvpn delete refunded quota: used = %d, want 65", used)
	}

	// Repeated reset is idempotent and keeps manual disables.
	if err := svc.ResetUsage(admin.Id); err != nil {
		t.Fatalf("second reset: %v", err)
	}
	if err := svc.ResetUsage(admin.Id); err != nil {
		t.Fatalf("third reset: %v", err)
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatal(err)
	}
	if used, lifetime := adminUsed(t, db, admin.Id); used != 0 || lifetime != 0 {
		t.Fatalf("after repeated reset used/lifetime = %d/%d, want 0/0", used, lifetime)
	}
	if _, _, enable, _ := xrayCounters(t, db, "c-manual"); enable {
		t.Fatal("repeated reset re-enabled manually disabled xray client")
	}
	if up, down, enable, _ := ovpnState(t, db, "ov1"); up != 110 || down != 100 || !enable {
		t.Fatalf("ov1 after repeated reset = %d/%d enable=%v, want 110/100 true", up, down, enable)
	}
}

func TestAdminQuotaLimitDisablesAndResetReleasesOnlyQuotaDisabled(t *testing.T) {
	db := setupQuotaResetDB(t)
	svc := &AdminService{}
	admin := seedQuotaAdmin(t, db, "limited-admin", 500)

	seedXrayClient(t, db, admin.Id, "c1", 150, 150, true)      // 300
	seedXrayClient(t, db, admin.Id, "c-manual", 25, 25, false) // 50 manual
	seedOVPNUser(t, db, admin.Id, "ov1", 100, 100, true)       // 200
	seedOVPNUser(t, db, admin.Id, "ov-manual", 5, 5, false)    // 10 manual
	// total 560 > limit 500

	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatalf("sync over limit: %v", err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 560 {
		t.Fatalf("used = %d, want 560", used)
	}
	if _, _, enable, qd := xrayCounters(t, db, "c1"); enable || !qd {
		t.Fatalf("c1 over limit enable=%v quota_disabled=%v, want false/true", enable, qd)
	}
	if _, _, enable, qd := ovpnState(t, db, "ov1"); enable || !qd {
		t.Fatalf("ov1 over limit enable=%v quota_disabled=%v, want false/true", enable, qd)
	}
	if _, _, enable, qd := xrayCounters(t, db, "c-manual"); enable || qd {
		t.Fatalf("c-manual enable=%v quota_disabled=%v, want false/false", enable, qd)
	}
	if _, _, enable, qd := ovpnState(t, db, "ov-manual"); enable || qd {
		t.Fatalf("ov-manual enable=%v quota_disabled=%v, want false/false", enable, qd)
	}

	// Reset while limited: only quota-disabled clients come back,
	// historical counters unchanged.
	if err := svc.ResetUsage(admin.Id); err != nil {
		t.Fatalf("reset while limited: %v", err)
	}
	if used, lifetime := adminUsed(t, db, admin.Id); used != 0 || lifetime != 0 {
		t.Fatalf("after limited reset used/lifetime = %d/%d, want 0/0", used, lifetime)
	}
	if up, down, enable, qd := xrayCounters(t, db, "c1"); up != 150 || down != 150 || !enable || qd {
		t.Fatalf("c1 after limited reset = %d/%d enable=%v qd=%v, want 150/150 true/false", up, down, enable, qd)
	}
	if up, down, enable, qd := ovpnState(t, db, "ov1"); up != 100 || down != 100 || !enable || qd {
		t.Fatalf("ov1 after limited reset = %d/%d enable=%v qd=%v, want 100/100 true/false", up, down, enable, qd)
	}
	if _, _, enable, _ := xrayCounters(t, db, "c-manual"); enable {
		t.Fatal("limited reset re-enabled manually disabled xray client")
	}
	if _, _, enable, _ := ovpnState(t, db, "ov-manual"); enable {
		t.Fatal("limited reset re-enabled manually disabled openvpn client")
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatal(err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 0 {
		t.Fatalf("sync after limited reset used = %d, want 0", used)
	}

	// Push over the limit again, then raise the limit instead of resetting:
	// quota-disabled clients return, manual ones stay off.
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", "c1").
		Update("down", 700).Error; err != nil { // +550 post-reset
		t.Fatal(err)
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatal(err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 550 {
		t.Fatalf("used after new traffic = %d, want 550", used)
	}
	if _, _, enable, qd := xrayCounters(t, db, "c1"); enable || !qd {
		t.Fatalf("c1 re-limited enable=%v qd=%v, want false/true", enable, qd)
	}
	if _, _, enable, qd := ovpnState(t, db, "ov1"); enable || !qd {
		t.Fatalf("ov1 re-limited enable=%v qd=%v, want false/true", enable, qd)
	}
	if _, err := svc.Update(admin.Id, AdminPayload{DataLimit: 100000}); err != nil {
		t.Fatalf("raise limit: %v", err)
	}
	if _, _, enable, qd := xrayCounters(t, db, "c1"); !enable || qd {
		t.Fatalf("c1 after limit raise enable=%v qd=%v, want true/false", enable, qd)
	}
	if _, _, enable, qd := ovpnState(t, db, "ov1"); !enable || qd {
		t.Fatalf("ov1 after limit raise enable=%v qd=%v, want true/false", enable, qd)
	}
	if _, _, enable, _ := xrayCounters(t, db, "c-manual"); enable {
		t.Fatal("limit raise re-enabled manually disabled xray client")
	}
	if _, _, enable, _ := ovpnState(t, db, "ov-manual"); enable {
		t.Fatal("limit raise re-enabled manually disabled openvpn client")
	}
	// Raising the limit does not erase counted usage.
	if used, _ := adminUsed(t, db, admin.Id); used != 550 {
		t.Fatalf("used after limit raise = %d, want 550", used)
	}
}

// TestAdminQuotaMigrationFromOffsetModel replays the exact account state
// found on the Turkey panel (dev+adebe0a1, offset-model accounting)
// through the first sync of this build: used_bytes must not move for any
// account, the limited state must be preserved, and only post-install
// traffic may count afterwards.
func TestAdminQuotaMigrationFromOffsetModel(t *testing.T) {
	db := setupQuotaResetDB(t)
	svc := &AdminService{}

	// owner: used=297,873,898 lifetime=6,052,183,095 offset=-285,129,624
	// seeded=1; aggregate client counters = used+offset = 12,744,274.
	owner := seedQuotaAdmin(t, db, "mig-owner", 0)
	seedXrayClient(t, db, owner.Id, "mig-owner-c1", 6000000, 6744274, true)
	// sim: limit 5000 used=15601 lifetime=0 offset=-15521 seeded=0;
	// aggregate = 80. Quota-disabled + manually disabled clients.
	sim := seedQuotaAdmin(t, db, "mig-sim", 5000)
	seedXrayClient(t, db, sim.Id, "mig-sim-c1", 30, 30, true)
	seedXrayClient(t, db, sim.Id, "mig-sim-manual", 10, 10, false)
	// operator: limit 1GiB used=0 offset=11,534,336 seeded=0;
	// aggregate = 11,534,336 of pre-reset historical traffic.
	operator := seedQuotaAdmin(t, db, "mig-operator", 1024*1024*1024)
	seedOVPNUser(t, db, operator.Id, "mig-op-ov1", 5000000, 6534336, true)

	setState := func(id int, used, lifetime, offset int64, seeded bool) {
		t.Helper()
		if err := db.Model(&model.User{}).Where("id = ?", id).Updates(map[string]any{
			"used_bytes": used, "lifetime_used_bytes": lifetime,
			"usage_reset_offset": offset, "usage_seeded": seeded,
		}).Error; err != nil {
			t.Fatalf("seed state admin %d: %v", id, err)
		}
	}
	setState(owner.Id, 297873898, 6052183095, -285129624, true)
	setState(sim.Id, 15601, 0, -15521, false)
	setState(operator.Id, 0, 0, 11534336, false)
	// Stale watermarks from the foreign build must not resurrect traffic.
	if err := db.Create(&model.AdminUsageWatermark{
		Source: "xray", Key: "mig-owner-c1", AdminId: owner.Id, CountedUp: 0, CountedDown: 0,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatalf("first sync after install: %v", err)
	}

	check := func(id int, wantUsed, wantOffset int64) {
		t.Helper()
		var u model.User
		if err := db.Where("id = ?", id).First(&u).Error; err != nil {
			t.Fatal(err)
		}
		if u.UsedBytes != wantUsed || u.LifetimeUsedBytes != wantUsed {
			t.Fatalf("admin %d used/lifetime = %d/%d, want %d/%d (no jump on first sync)",
				id, u.UsedBytes, u.LifetimeUsedBytes, wantUsed, wantUsed)
		}
		if u.UsageResetOffset != wantOffset {
			t.Fatalf("admin %d offset = %d, want %d preserved", id, u.UsageResetOffset, wantOffset)
		}
		if !u.UsageSeeded {
			t.Fatalf("admin %d not seeded after conversion", id)
		}
	}
	check(owner.Id, 297873898, -285129624) // no jump to lifetime 6,052,183,095
	check(sim.Id, 15601, -15521)           // still over its 5000 limit
	check(operator.Id, 0, 11534336)        // historical traffic stays excluded

	// Sim was and stays limited: its enabled client is quota-disabled by
	// the sync, the manual one stays manual.
	if _, _, enable, qd := xrayCounters(t, db, "mig-sim-c1"); enable || !qd {
		t.Fatalf("mig-sim-c1 enable=%v qd=%v, want false/true", enable, qd)
	}
	if _, _, enable, qd := xrayCounters(t, db, "mig-sim-manual"); enable || qd {
		t.Fatalf("mig-sim-manual enable=%v qd=%v, want false/false", enable, qd)
	}
	// Owner/operator clients untouched.
	if up, down, enable, _ := xrayCounters(t, db, "mig-owner-c1"); up != 6000000 || down != 6744274 || !enable {
		t.Fatalf("mig-owner-c1 = %d/%d enable=%v, want unchanged enabled", up, down, enable)
	}
	if _, _, enable, _ := ovpnState(t, db, "mig-op-ov1"); !enable {
		t.Fatal("operator openvpn client disabled by migration sync")
	}

	// Only post-install traffic counts from here.
	if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", "mig-owner-c1").
		Update("down", 6744374).Error; err != nil { // +100
		t.Fatal(err)
	}
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "mig-op-ov1").
		Update("up", 5000100).Error; err != nil { // +100
		t.Fatal(err)
	}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatal(err)
	}
	check(owner.Id, 297873998, -285129624)
	check(operator.Id, 100, 11534336)
	check(sim.Id, 15601, -15521)

	// Resetting the migrated sim admin releases only its quota-disabled
	// client and zeroes only the admin counter.
	if err := svc.ResetUsage(sim.Id); err != nil {
		t.Fatalf("reset migrated sim: %v", err)
	}
	check(sim.Id, 0, 80)
	if up, down, enable, qd := xrayCounters(t, db, "mig-sim-c1"); up != 30 || down != 30 || !enable || qd {
		t.Fatalf("mig-sim-c1 after reset = %d/%d enable=%v qd=%v, want 30/30 true/false", up, down, enable, qd)
	}
	if _, _, enable, _ := xrayCounters(t, db, "mig-sim-manual"); enable {
		t.Fatal("reset re-enabled manually disabled migrated client")
	}
}

// TestAdminQuotaMigrationFlushBeforeSync: deleting a client before the
// first sync on a foreign-model database must not fold its historical
// counters into the admin's usage.
func TestAdminQuotaMigrationFlushBeforeSync(t *testing.T) {
	db := setupQuotaResetDB(t)
	admin := seedQuotaAdmin(t, db, "mig-flush", 0)
	rec := seedXrayClient(t, db, admin.Id, "mig-flush-c1", 4000, 6000, true)
	seedXrayClient(t, db, admin.Id, "mig-flush-c2", 100, 100, true)
	if err := db.Model(&model.User{}).Where("id = ?", admin.Id).Updates(map[string]any{
		"used_bytes": 500, "lifetime_used_bytes": 999999,
		"usage_reset_offset": 9700, "usage_seeded": true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := (&core.ClientService{}).Delete(&core.InboundService{}, rec.Id, false); err != nil {
		t.Fatalf("delete client: %v", err)
	}
	var u model.User
	if err := db.Where("id = ?", admin.Id).First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if u.UsedBytes != 500 || u.LifetimeUsedBytes != 500 {
		t.Fatalf("used/lifetime after pre-sync delete = %d/%d, want 500/500", u.UsedBytes, u.LifetimeUsedBytes)
	}
	svc := &AdminService{}
	if err := svc.SyncAdminUsedBytes(); err != nil {
		t.Fatal(err)
	}
	if used, _ := adminUsed(t, db, admin.Id); used != 500 {
		t.Fatalf("used after sync = %d, want 500", used)
	}
}
