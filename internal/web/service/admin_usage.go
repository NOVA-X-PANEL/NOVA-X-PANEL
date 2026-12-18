package service

import (
	"sync"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"

	"gorm.io/gorm"
)

// Admin lifetime usage accounting.
//
// An admin's used_bytes used to be recomputed on every read as the SUM of
// its current clients' traffic, so deleting a client handed its traffic
// back and reset the admin's quota. Instead, usage is now folded into a
// monotonic lifetime counter (users.lifetime_used_bytes, mirrored into
// used_bytes): every sync adds only the not-yet-counted delta of each
// client's cumulative counters, tracked per client in
// model.AdminUsageWatermark. Deleting a client, or resetting the
// client's own counters, can therefore never rewind the admin's usage.
//
// adminUsageMu serializes the fold and the delete-time flushes so
// concurrent syncs (traffic job, admin reads, client deletes) can never
// double-count a delta.
var adminUsageMu sync.Mutex

const (
	adminUsageSourceOpenVPN = "openvpn"
	adminUsageSourceXray    = "xray"
)

// usageDelta returns the not-yet-counted part of a cumulative counter.
// If the counter went backwards (the client's usage was reset), the
// whole current value counts as fresh traffic.
func usageDelta(cur, counted int64) int64 {
	if cur < 0 {
		cur = 0
	}
	if counted < 0 {
		counted = 0
	}
	if cur >= counted {
		return cur - counted
	}
	return cur
}

type ownedTrafficRow struct {
	Key   string `gorm:"column:key"`
	Owner int    `gorm:"column:owner"`
	Up    int64  `gorm:"column:up"`
	Down  int64  `gorm:"column:down"`
}

// FoldAdminUsage folds every owned client's pending traffic delta into
// its owner's lifetime counter and returns the per-admin lifetime map.
// It persists lifetime_used_bytes (and the per-account seed flag) but
// leaves used_bytes to the caller, so panel.AdminService keeps owning
// the limit-transition side effects driven by the stored value.
func FoldAdminUsage(db *gorm.DB) (map[int]int64, error) {
	adminUsageMu.Lock()
	defer adminUsageMu.Unlock()
	return foldAdminUsageLocked(db)
}

func foldAdminUsageLocked(db *gorm.DB) (map[int]int64, error) {
	var users []model.User
	if err := db.Model(&model.User{}).
		Select("id", "used_bytes", "lifetime_used_bytes", "usage_seeded", "usage_reset_offset").
		Find(&users).Error; err != nil {
		return nil, err
	}

	watermarks, err := loadWatermarks(db)
	if err != nil {
		return nil, err
	}

	rows, err := ownedTrafficRows(db)
	if err != nil {
		return nil, err
	}
	rowsByOwner := map[int][]ownedTrafficRow{}
	for _, row := range rows {
		if row.Owner > 0 && row.Key != "" {
			rowsByOwner[row.Owner] = append(rowsByOwner[row.Owner], row)
		}
	}

	now := time.Now().UnixMilli()
	lifetime := make(map[int]int64, len(users))
	for _, user := range users {
		base := user.LifetimeUsedBytes
		seeded := user.UsageSeeded
		var aggregate int64
		for _, row := range rowsByOwner[user.Id] {
			aggregate += row.Up + row.Down
		}
		if !seeded || base != user.UsedBytes {
			// First fold for this account, or a database written by an
			// offset-model build (used_bytes = aggregate -
			// usage_reset_offset, lifetime_used_bytes stale or zero):
			// the stored used_bytes is the authoritative quota usage.
			// Adopt it as the lifetime baseline and re-baseline every
			// watermark at the clients' current counters, so the first
			// sync after install leaves used_bytes — and therefore the
			// limited state — exactly as it was, and only traffic from
			// now on folds in. In this build's own writes lifetime and
			// used_bytes always move together, so a mismatch can only
			// be a foreign-model row (or a crash between fold and the
			// used_bytes mirror, where forgiving the in-flight delta
			// preserves the visible quota state).
			base = user.UsedBytes
			for _, row := range rowsByOwner[user.Id] {
				if err := upsertWatermark(db, watermarks, row, now); err != nil {
					return nil, err
				}
			}
			seeded = true
		} else {
			for _, row := range rowsByOwner[user.Id] {
				d, err := foldRowDelta(db, watermarks, row, now)
				if err != nil {
					return nil, err
				}
				base += d
			}
		}
		if base < 0 {
			base = 0
		}
		lifetime[user.Id] = base
		// Keep the offset-model equivalent in step: aggregate - used.
		offset := aggregate - base
		if base != user.LifetimeUsedBytes || seeded != user.UsageSeeded || offset != user.UsageResetOffset {
			if err := db.Model(&model.User{}).Where("id = ?", user.Id).
				Updates(map[string]any{
					"lifetime_used_bytes": base,
					"usage_seeded":        seeded,
					"usage_reset_offset":  offset,
				}).Error; err != nil {
				return nil, err
			}
		}
	}
	return lifetime, nil
}

// ownedTrafficRows lists the cumulative counters of every client that
// belongs to a panel account: Xray clients (clients ⋈ client_traffics)
// and OpenVPN users — the same population the old aggregate summed.
func ownedTrafficRows(db *gorm.DB) ([]ownedTrafficRow, error) {
	rows := []ownedTrafficRow{}

	var xrayRows []ownedTrafficRow
	if err := db.Table("clients AS c").
		Select("c.email AS key, c.owner_admin_id AS owner, COALESCE(ct.up, 0) AS up, COALESCE(ct.down, 0) AS down").
		Joins("LEFT JOIN client_traffics AS ct ON ct.email = c.email").
		Where("c.owner_admin_id > 0").
		Scan(&xrayRows).Error; err != nil {
		return nil, err
	}
	for _, r := range xrayRows {
		r.Key = adminUsageSourceXray + "\x00" + r.Key
		rows = append(rows, r)
	}

	if db.Migrator().HasTable("open_vpn_users") {
		var ovpnRows []ownedTrafficRow
		if err := db.Table("open_vpn_users").
			Select("name AS key, owner_admin_id AS owner, COALESCE(up, 0) AS up, COALESCE(down, 0) AS down").
			Where("owner_admin_id > 0").
			Scan(&ovpnRows).Error; err != nil {
			return nil, err
		}
		for _, r := range ovpnRows {
			r.Key = adminUsageSourceOpenVPN + "\x00" + r.Key
			rows = append(rows, r)
		}
	}
	return rows, nil
}

func loadWatermarks(db *gorm.DB) (map[string]*model.AdminUsageWatermark, error) {
	out := map[string]*model.AdminUsageWatermark{}
	if !db.Migrator().HasTable(&model.AdminUsageWatermark{}) {
		return out, nil
	}
	var rows []model.AdminUsageWatermark
	if err := db.Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		out[rows[i].Source+"\x00"+rows[i].Key] = &rows[i]
	}
	return out, nil
}

// upsertWatermark stores the client's current counters as counted,
// without adding anything to any lifetime counter.
func upsertWatermark(db *gorm.DB, cache map[string]*model.AdminUsageWatermark, row ownedTrafficRow, now int64) error {
	source, key := splitOwnedKey(row.Key)
	wm, ok := cache[row.Key]
	if !ok {
		wm = &model.AdminUsageWatermark{Source: source, Key: key}
		cache[row.Key] = wm
	}
	wm.AdminId = row.Owner
	wm.CountedUp = row.Up
	wm.CountedDown = row.Down
	wm.UpdatedAt = now
	if wm.Id > 0 {
		return db.Save(wm).Error
	}
	return db.Create(wm).Error
}

// foldRowDelta adds the client's not-yet-counted delta to the returned
// value and advances its watermark to the current counters.
func foldRowDelta(db *gorm.DB, cache map[string]*model.AdminUsageWatermark, row ownedTrafficRow, now int64) (int64, error) {
	wm, ok := cache[row.Key]
	var countedUp, countedDown int64
	if ok {
		countedUp, countedDown = wm.CountedUp, wm.CountedDown
	}
	d := usageDelta(row.Up, countedUp) + usageDelta(row.Down, countedDown)
	if !ok || wm.CountedUp != row.Up || wm.CountedDown != row.Down || wm.AdminId != row.Owner {
		if err := upsertWatermark(db, cache, row, now); err != nil {
			return 0, err
		}
	}
	return d, nil
}

func splitOwnedKey(full string) (string, string) {
	for i := 0; i < len(full); i++ {
		if full[i] == '\x00' {
			return full[:i], full[i+1:]
		}
	}
	return "", full
}

// ResetAdminLifetimeUsage zeroes an admin's lifetime counter and
// re-baselines the watermarks of the admin's current clients at their
// present counters. It backs the owner's explicit "reset admin quota"
// action: unlike a client delete or a client-level traffic reset, this
// deliberate reset DOES hand the quota back. The clients' own counters
// are NOT touched — their historical usage stays exactly as it was,
// and only traffic generated after the reset folds into the admin's
// counter again.
func ResetAdminLifetimeUsage(db *gorm.DB, adminID int) error {
	adminUsageMu.Lock()
	defer adminUsageMu.Unlock()

	var user model.User
	if err := db.Model(&model.User{}).Select("id").
		Where("id = ?", adminID).First(&user).Error; err != nil {
		return err
	}
	rows, err := ownedTrafficRows(db)
	if err != nil {
		return err
	}
	watermarks, err := loadWatermarks(db)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	var aggregate int64
	for _, row := range rows {
		if row.Owner != adminID {
			continue
		}
		aggregate += row.Up + row.Down
		if err := upsertWatermark(db, watermarks, row, now); err != nil {
			return err
		}
	}
	// usage_reset_offset keeps the offset-model equivalent in step:
	// after the reset, aggregate - offset must read as zero usage.
	return db.Model(&model.User{}).Where("id = ?", adminID).
		Updates(map[string]any{
			"used_bytes":          0,
			"lifetime_used_bytes": 0,
			"usage_seeded":        true,
			"usage_reset_offset":  aggregate,
		}).Error
}

// FlushOpenVPNUserUsage folds a soon-to-be-deleted OpenVPN user's
// not-yet-counted traffic into its owner's lifetime usage, so the
// delete cannot hand the traffic back. Call it before removing the row.
func FlushOpenVPNUserUsage(db *gorm.DB, name string) {
	adminUsageMu.Lock()
	defer adminUsageMu.Unlock()

	var user model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return
	}
	flushClientUsageLocked(db, adminUsageSourceOpenVPN, user.Name, user.OwnerAdminId, user.Up, user.Down)
}

// FlushClientTrafficUsage is FlushOpenVPNUserUsage for an Xray client,
// addressed by email. The owner is taken from the client record, falling
// back to the watermark's last known owner when the record is already
// gone (bulk delete paths remove records before traffic rows).
func FlushClientTrafficUsage(db *gorm.DB, email string) {
	adminUsageMu.Lock()
	defer adminUsageMu.Unlock()

	var traffic struct {
		Up   int64
		Down int64
	}
	if err := db.Table("client_traffics").
		Select("COALESCE(up, 0) AS up, COALESCE(down, 0) AS down").
		Where("email = ?", email).Scan(&traffic).Error; err != nil {
		return
	}
	owner := 0
	var record model.ClientRecord
	if err := db.Where("email = ?", email).First(&record).Error; err == nil {
		owner = int(record.OwnerAdminId)
	}
	flushClientUsageLocked(db, adminUsageSourceXray, email, owner, traffic.Up, traffic.Down)
}

// flushClientUsageLocked adds the client's pending delta to its owner's
// lifetime counter (and its used_bytes mirror) and advances the
// watermark. When the owner account has not been seeded yet, its stored
// used_bytes still holds the old aggregate — which already includes
// this client's full counters — so only the watermark advances.
func flushClientUsageLocked(db *gorm.DB, source, key string, owner int, up, down int64) {
	var wm model.AdminUsageWatermark
	wmErr := db.Where("source = ? AND key = ?", source, key).First(&wm).Error
	if owner <= 0 {
		if wmErr != nil {
			return
		}
		owner = wm.AdminId
	}
	if owner <= 0 {
		return
	}

	var admin model.User
	if err := db.Model(&model.User{}).
		Select("id", "used_bytes", "lifetime_used_bytes", "usage_seeded").
		Where("id = ?", owner).First(&admin).Error; err != nil {
		return
	}

	now := time.Now().UnixMilli()
	if !admin.UsageSeeded || admin.LifetimeUsedBytes != admin.UsedBytes {
		// Foreign-model row (see foldAdminUsageLocked): used_bytes is
		// authoritative and already includes this client's counters, so
		// convert the account first — re-baseline every watermark at
		// current counters — instead of folding historical traffic in.
		// The watermark write below then records this client as counted.
		rows, err := ownedTrafficRows(db)
		if err == nil {
			watermarks, wErr := loadWatermarks(db)
			if wErr == nil {
				var aggregate int64
				for _, row := range rows {
					if row.Owner != owner {
						continue
					}
					aggregate += row.Up + row.Down
					_ = upsertWatermark(db, watermarks, row, now)
				}
				_ = db.Model(&model.User{}).Where("id = ?", owner).
					Updates(map[string]any{
						"lifetime_used_bytes": admin.UsedBytes,
						"usage_seeded":        true,
						"usage_reset_offset":  aggregate - admin.UsedBytes,
					}).Error
				// Refresh the watermark view for the write below.
				wmErr = db.Where("source = ? AND key = ?", source, key).First(&wm).Error
			}
		}
	} else {
		var countedUp, countedDown int64
		if wmErr == nil {
			countedUp, countedDown = wm.CountedUp, wm.CountedDown
		}
		if d := usageDelta(up, countedUp) + usageDelta(down, countedDown); d > 0 {
			_ = db.Model(&model.User{}).Where("id = ?", owner).
				Updates(map[string]any{
					"lifetime_used_bytes": gorm.Expr("lifetime_used_bytes + ?", d),
					"used_bytes":          gorm.Expr("used_bytes + ?", d),
					"usage_reset_offset":  gorm.Expr("usage_reset_offset - ?", d),
				}).Error
		}
	}

	if wmErr == nil {
		_ = db.Model(&model.AdminUsageWatermark{}).Where("id = ?", wm.Id).
			Updates(map[string]any{
				"admin_id":     owner,
				"counted_up":   up,
				"counted_down": down,
				"updated_at":   now,
			}).Error
	} else {
		_ = db.Create(&model.AdminUsageWatermark{
			Source: source, Key: key, AdminId: owner,
			CountedUp: up, CountedDown: down, UpdatedAt: now,
		}).Error
	}
}
