package panel

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	core "github.com/mhsanaei/3x-ui/v3/internal/web/service"

	"gorm.io/gorm"
)

// RBAC (NOVA X PANEL) — admin account management service.
//
// Panel accounts live in model.User; each is bound to exactly one
// model.AdminRole. The first account (id 1 order) holds the owner role.

type AdminService struct{}

// adminUsageMu serializes the quota-usage sweep against an explicit
// admin-quota reset, so a sweep that read the pre-reset offset can
// never write the pre-reset usage back over the reset.
var adminUsageMu sync.Mutex

// AdminPayload is the create/update body for a panel account.
type AdminPayload struct {
	Username            string          `json:"username" form:"username"`
	Password            string          `json:"password" form:"password"`
	RoleId              int             `json:"roleId" form:"roleId"`
	Status              string          `json:"status" form:"status"`
	DataLimit           int64           `json:"dataLimit" form:"dataLimit"`
	PermissionOverrides json.RawMessage `json:"permissionOverrides"`
	// ApiAccess lets the account mint its own API token, which then carries this
	// account's role over the API.
	ApiAccess *bool `json:"apiAccess" form:"apiAccess"`
	// TelegramShopAccess gates access to the Telegram Shop management page.
	TelegramShopAccess *bool `json:"telegramShopAccess" form:"telegramShopAccess"`
}

// UnmarshalJSON accepts both camelCase and snake_case keys (e.g. data_limit, role_id, api_access).
func (p *AdminPayload) UnmarshalJSON(data []byte) error {
	type Alias AdminPayload
	aux := struct {
		*Alias
		DataLimitSnake           *int64           `json:"data_limit"`
		RoleIdSnake              *int             `json:"role_id"`
		ApiAccessSnake           *bool            `json:"api_access"`
		TelegramShopAccessSnake  *bool            `json:"telegram_shop_access"`
		PermissionOverridesSnake *json.RawMessage `json:"permission_overrides"`
	}{
		Alias: (*Alias)(p),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.DataLimitSnake != nil && p.DataLimit == 0 {
		p.DataLimit = *aux.DataLimitSnake
	}
	if aux.RoleIdSnake != nil && p.RoleId == 0 {
		p.RoleId = *aux.RoleIdSnake
	}
	if aux.ApiAccessSnake != nil && p.ApiAccess == nil {
		p.ApiAccess = aux.ApiAccessSnake
	}
	if aux.TelegramShopAccessSnake != nil && p.TelegramShopAccess == nil {
		p.TelegramShopAccess = aux.TelegramShopAccessSnake
	}
	if aux.PermissionOverridesSnake != nil && len(p.PermissionOverrides) == 0 {
		p.PermissionOverrides = *aux.PermissionOverridesSnake
	}
	return nil
}

// AdminView is the API representation of a panel account (password omitted).
type AdminView struct {
	Id                  int    `json:"id"`
	Username            string `json:"username"`
	RoleId              int    `json:"roleId"`
	RoleName            string `json:"roleName"`
	RoleSlug            string `json:"roleSlug"`
	OwnerRole           bool   `json:"ownerRole"`
	Status              string `json:"status"`
	IsSelf              bool   `json:"isSelf"`
	DataLimit           int64  `json:"dataLimit"`
	UsedBytes           int64  `json:"usedBytes"`
	TotalUsers          int64  `json:"totalUsers"`
	Limited             bool   `json:"limited"`
	ApiAccess           bool   `json:"apiAccess"`
	TelegramShopAccess  bool   `json:"telegramShopAccess"`
	PermissionOverrides any    `json:"permission_overrides,omitempty"`
	CreatedAt           int64  `json:"createdAt"`
	UpdatedAt           int64  `json:"updatedAt"`
}

// AdminStats summarises panel accounts for the admins page.
type AdminStats struct {
	TotalAdmins    int64 `json:"totalAdmins"`
	ActiveAdmins   int64 `json:"activeAdmins"`
	DisabledAdmins int64 `json:"disabledAdmins"`
	LimitedAdmins  int64 `json:"limitedAdmins"`
}

// adminQuotaUsed converts the raw aggregate of an admin's client
// counters into the traffic counted against the admin's quota. The
// reset offset is the aggregate captured at the last admin-quota
// reset, so pre-reset client traffic is excluded without touching the
// clients' own counters.
func adminQuotaUsed(aggregate, resetOffset int64) int64 {
	used := aggregate - resetOffset
	if used < 0 {
		return 0
	}
	return used
}

// adminUsageRow is one grouped aggregate over the clients table.
type adminUsageRow struct {
	AdminID   int
	UsedBytes int64
	Count     int64
}

// adminUsageByOwner aggregates per-admin traffic and owned-client counts.
// Clients carry owner_admin_id; their traffic lives in client_traffics, keyed
// by email.
func adminUsageByOwner(db *gorm.DB) (map[int]int64, map[int]int64, error) {
	used := map[int]int64{}
	counts := map[int]int64{}

	var usage []adminUsageRow
	if err := db.Table("clients AS c").
		Select("c.owner_admin_id AS admin_id, COALESCE(SUM(COALESCE(ct.up, 0) + COALESCE(ct.down, 0)), 0) AS used_bytes, COUNT(DISTINCT c.email) AS count").
		Joins("LEFT JOIN client_traffics AS ct ON ct.email = c.email").
		Where("c.owner_admin_id > 0").
		Group("c.owner_admin_id").
		Scan(&usage).Error; err != nil {
		return used, counts, err
	}
	for _, row := range usage {
		if row.AdminID <= 0 {
			continue
		}
		used[row.AdminID] = row.UsedBytes
		counts[row.AdminID] = row.Count
	}

	// Aggregate OpenVPN clients usage by owner_admin_id
	if db.Migrator().HasTable("open_vpn_users") {
		var ovpnUsage []adminUsageRow
		if err := db.Table("open_vpn_users").
			Select("owner_admin_id AS admin_id, COALESCE(SUM(COALESCE(up, 0) + COALESCE(down, 0)), 0) AS used_bytes, COUNT(*) AS count").
			Where("owner_admin_id > 0").
			Group("owner_admin_id").
			Scan(&ovpnUsage).Error; err == nil {
			for _, row := range ovpnUsage {
				if row.AdminID <= 0 {
					continue
				}
				used[row.AdminID] += row.UsedBytes
				counts[row.AdminID] += row.Count
			}
		}
	}

	// Aggregate the IPsec (L2TP/IKEv2 share one L2TPUser row per
	// identity) and OpenConnect module counters by owner_admin_id.
	// Without these the 5 s SyncAdminUsedBytes sweep under-counted an
	// admin whose clients use L2TP or OpenConnect, so a client could
	// exceed its admin's data limit through those protocols while the
	// admin view still showed headroom (F2). The module counters are
	// disjoint from client_traffics (Xray-only), so summing all four
	// tables mirrors the folded per-client totals the Clients list
	// shows.
	for _, modModel := range []any{
		&model.L2TPUser{},
		&model.OpenConnectUser{},
	} {
		if !db.Migrator().HasTable(modModel) {
			continue
		}
		var modUsage []adminUsageRow
		if err := db.Model(modModel).
			Select("owner_admin_id AS admin_id, COALESCE(SUM(COALESCE(up, 0) + COALESCE(down, 0)), 0) AS used_bytes, COUNT(*) AS count").
			Where("owner_admin_id > 0").
			Group("owner_admin_id").
			Scan(&modUsage).Error; err == nil {
			for _, row := range modUsage {
				if row.AdminID <= 0 {
					continue
				}
				used[row.AdminID] += row.UsedBytes
				counts[row.AdminID] += row.Count
			}
		}
	}

	return used, counts, nil
}

func validAdminStatus(status string) bool {
	return status == model.AdminStatusActive || status == model.AdminStatusDisabled
}

func normalizeAdminStatus(status string) string {
	status = strings.TrimSpace(strings.ToLower(status))
	if status == "" {
		return model.AdminStatusActive
	}
	return status
}

func (s *AdminService) roleByID(tx *gorm.DB, roleID int) (*model.AdminRole, error) {
	if roleID <= 0 {
		return nil, errors.New("role is required")
	}
	var role model.AdminRole
	if err := tx.Where("id = ?", roleID).First(&role).Error; err != nil {
		return nil, err
	}
	return &role, nil
}

func (s *AdminService) ownerRoleID(tx *gorm.DB) (int, error) {
	var role model.AdminRole
	if err := tx.Where("slug = ?", model.AdminRoleSlugOwner).First(&role).Error; err != nil {
		return 0, err
	}
	return role.Id, nil
}

func adminToView(user *model.User, role *model.AdminRole, selfID int, usedBytes, totalUsers int64) *AdminView {
	view := &AdminView{
		Id:                 user.Id,
		Username:           user.Username,
		RoleId:             user.RoleId,
		Status:             user.Status,
		IsSelf:             user.Id == selfID,
		DataLimit:          user.DataLimit,
		UsedBytes:          usedBytes,
		TotalUsers:         totalUsers,
		Limited:            user.DataLimit > 0 && usedBytes >= user.DataLimit,
		ApiAccess:          user.ApiAccess || (role != nil && role.OwnerRole),
		TelegramShopAccess: user.TelegramShopAccess || (role != nil && role.OwnerRole),
		CreatedAt:          user.CreatedAt,
		UpdatedAt:          user.UpdatedAt,
	}
	if role != nil {
		view.RoleName = role.Name
		view.RoleSlug = role.Slug
		view.OwnerRole = role.OwnerRole
	}
	if strings.TrimSpace(user.PermissionOverridesJSON) != "" {
		var overrides any
		if err := json.Unmarshal([]byte(user.PermissionOverridesJSON), &overrides); err == nil && overrides != nil {
			view.PermissionOverrides = overrides
		}
	}
	return view
}

// List returns every panel account with its role resolved.
func (s *AdminService) List() ([]*AdminView, error) {
	_ = s.SyncAdminUsedBytes()
	db := database.GetDB()
	var users []model.User
	if err := db.Order("id ASC").Find(&users).Error; err != nil {
		return nil, err
	}

	roleIDs := make([]int, 0, len(users))
	for _, user := range users {
		roleIDs = append(roleIDs, user.RoleId)
	}

	roles := map[int]*model.AdminRole{}
	if len(roleIDs) > 0 {
		var rows []model.AdminRole
		if err := db.Where("id IN ?", roleIDs).Find(&rows).Error; err != nil {
			return nil, err
		}
		for i := range rows {
			roles[rows[i].Id] = &rows[i]
		}
	}

	used, counts, err := adminUsageByOwner(db)
	if err != nil {
		return nil, err
	}

	out := make([]*AdminView, 0, len(users))
	for i := range users {
		quotaUsed := adminQuotaUsed(used[users[i].Id], users[i].UsageResetOffset)
		out = append(out, adminToView(&users[i], roles[users[i].RoleId], 0, quotaUsed, counts[users[i].Id]))
	}
	return out, nil
}

// ListFor returns the list with IsSelf marked relative to selfID.
func (s *AdminService) ListFor(selfID int) ([]*AdminView, error) {
	rows, err := s.List()
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		row.IsSelf = row.Id == selfID
	}
	return rows, nil
}

// Get returns one panel account.
func (s *AdminService) Get(id int) (*AdminView, error) {
	if id <= 0 {
		return nil, errors.New("invalid admin id")
	}
	_ = s.SyncAdminUsedBytes()
	db := database.GetDB()
	var user model.User
	if err := db.Where("id = ?", id).First(&user).Error; err != nil {
		return nil, err
	}
	role, _ := s.roleByID(db, user.RoleId)
	used, counts, err := adminUsageByOwner(db)
	if err != nil {
		return nil, err
	}
	quotaUsed := adminQuotaUsed(used[user.Id], user.UsageResetOffset)
	return adminToView(&user, role, 0, quotaUsed, counts[user.Id]), nil
}

// Stats summarises panel accounts, refreshing each account's aggregated usage
// first so the "limited" count reflects live traffic.
func (s *AdminService) Stats() (*AdminStats, error) {
	db := database.GetDB()

	if err := s.SyncAdminUsedBytes(); err != nil {
		return nil, err
	}

	var stats AdminStats
	if err := db.Model(&model.User{}).Count(&stats.TotalAdmins).Error; err != nil {
		return nil, err
	}
	if err := db.Model(&model.User{}).Where("status = ?", model.AdminStatusActive).Count(&stats.ActiveAdmins).Error; err != nil {
		return nil, err
	}
	if err := db.Model(&model.User{}).Where("status = ?", model.AdminStatusDisabled).Count(&stats.DisabledAdmins).Error; err != nil {
		return nil, err
	}
	if err := db.Model(&model.User{}).
		Where("data_limit > 0 AND used_bytes >= data_limit").
		Count(&stats.LimitedAdmins).Error; err != nil {
		return nil, err
	}
	return &stats, nil
}

// SyncAdminUsedBytes recomputes every account's quota usage (the
// aggregate of its clients' counters since the last admin-quota reset)
// and writes it back only when it changed. If an account has exceeded
// its data limit and its role specifies disconnectUsersWhenLimited,
// it auto-disables the admin's clients.
func (s *AdminService) SyncAdminUsedBytes() error {
	adminUsageMu.Lock()
	defer adminUsageMu.Unlock()
	db := database.GetDB()
	used, _, err := adminUsageByOwner(db)
	if err != nil {
		return err
	}

	var users []model.User
	if err := db.Model(&model.User{}).Select("id", "used_bytes", "usage_reset_offset", "data_limit", "role_id").Find(&users).Error; err != nil {
		return err
	}
	for _, user := range users {
		aggregate := used[user.Id]
		offset := user.UsageResetOffset
		next := adminQuotaUsed(aggregate, offset)
		if next < user.UsedBytes {
			// The aggregate dropped (a client's counters were reset,
			// a client was deleted or transferred out). Shift the
			// baseline down by the drop instead of rewinding the
			// admin's quota usage: the traffic already counted stays
			// counted, and the next bytes count immediately rather
			// than refilling the old baseline for free. Only a
			// deliberate admin-quota reset zeroes used_bytes.
			offset = aggregate - user.UsedBytes
			next = user.UsedBytes
		}

		wasLimited := user.DataLimit > 0 && user.UsedBytes >= user.DataLimit
		nowLimited := user.DataLimit > 0 && next >= user.DataLimit

		if next != user.UsedBytes || offset != user.UsageResetOffset {
			if err := db.Model(&model.User{}).Where("id = ?", user.Id).
				Updates(map[string]any{
					"used_bytes":         next,
					"usage_reset_offset": offset,
				}).Error; err != nil {
				return err
			}
		}

		// Enforce disconnectUsersWhenLimited when data limit is reached
		if nowLimited {
			// Reached limit: auto-disable all OpenVPN clients belonging to this admin
			_, _ = s.disableOpenVPNUsersForQuota(user.Id)

			// check if role has disconnectUsersWhenLimited
			var role model.AdminRole
			if db.Where("id = ?", user.RoleId).First(&role).Error == nil {
				if features, ok := decodeRoleJSON(role.FeaturesJSON).(map[string]any); ok {
					if b, ok := features["disconnectUsersWhenLimited"].(bool); ok && b {
						_, _ = s.disableUsersForQuota(user.Id)
					}
				}
			}
		} else if wasLimited && !nowLimited {
			// Traffic was reset / limit raised: re-activate OpenVPN clients
			_, _ = s.activateQuotaDisabledOpenVPNUsers(user.Id)

			// re-activate clients
			var role model.AdminRole
			if db.Where("id = ?", user.RoleId).First(&role).Error == nil {
				if features, ok := decodeRoleJSON(role.FeaturesJSON).(map[string]any); ok {
					if b, ok := features["disconnectUsersWhenLimited"].(bool); ok && b {
						_, _ = s.activateQuotaDisabledUsers(user.Id)
					}
				}
			}
		}
	}
	return nil
}

// Create adds a new panel account bound to the given role.
// RoleByID exposes the role lookup used by the anti-escalation checks.
func (s *AdminService) RoleByID(id int) (*model.AdminRole, error) {
	return s.roleByID(database.GetDB(), id)
}

func (s *AdminService) Create(payload AdminPayload) (*AdminView, error) {
	username := strings.TrimSpace(payload.Username)
	if username == "" {
		return nil, errors.New("username is required")
	}
	if strings.TrimSpace(payload.Password) == "" {
		return nil, errors.New("password is required")
	}
	status := normalizeAdminStatus(payload.Status)
	if !validAdminStatus(status) {
		return nil, errors.New("invalid status")
	}

	db := database.GetDB()
	role, err := s.roleByID(db, payload.RoleId)
	if err != nil {
		return nil, err
	}
	if role.OwnerRole {
		return nil, errors.New("cannot create a second owner account")
	}

	var count int64
	if err := db.Model(&model.User{}).Where("username = ?", username).Count(&count).Error; err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, errors.New("username already exists")
	}

	hashed, err := usedHashPassword(payload.Password)
	if err != nil {
		return nil, err
	}

	var overridesJSON string
	if len(payload.PermissionOverrides) > 0 && string(payload.PermissionOverrides) != "null" {
		overridesJSON = string(payload.PermissionOverrides)
	}

	user := &model.User{
		Username:                username,
		Password:                hashed,
		RoleId:                  payload.RoleId,
		Status:                  status,
		DataLimit:               payload.DataLimit,
		PermissionOverridesJSON: overridesJSON,
		ApiAccess:               payload.ApiAccess != nil && *payload.ApiAccess,
		TelegramShopAccess:      payload.TelegramShopAccess != nil && *payload.TelegramShopAccess,
	}
	if err := db.Create(user).Error; err != nil {
		return nil, err
	}
	return adminToView(user, role, 0, 0, 0), nil
}

// Update edits an account; the owner account cannot be demoted or disabled.
func (s *AdminService) Update(id int, payload AdminPayload) (*AdminView, error) {
	if id <= 0 {
		return nil, errors.New("invalid admin id")
	}
	db := database.GetDB()
	var user model.User
	if err := db.Where("id = ?", id).First(&user).Error; err != nil {
		return nil, err
	}

	currentRole, _ := s.roleByID(db, user.RoleId)
	isOwner := currentRole != nil && currentRole.OwnerRole

	updates := map[string]any{}

	if name := strings.TrimSpace(payload.Username); name != "" && name != user.Username {
		var count int64
		if err := db.Model(&model.User{}).Where("username = ? AND id <> ?", name, id).Count(&count).Error; err != nil {
			return nil, err
		}
		if count > 0 {
			return nil, errors.New("username already exists")
		}
		updates["username"] = name
	}

	if pw := strings.TrimSpace(payload.Password); pw != "" {
		hashed, err := usedHashPassword(pw)
		if err != nil {
			return nil, err
		}
		updates["password"] = hashed
	}

	if payload.DataLimit != user.DataLimit {
		updates["data_limit"] = payload.DataLimit
	}

	if payload.PermissionOverrides != nil {
		if len(payload.PermissionOverrides) == 0 || string(payload.PermissionOverrides) == "null" || string(payload.PermissionOverrides) == "{}" {
			updates["permission_overrides"] = ""
		} else {
			updates["permission_overrides"] = string(payload.PermissionOverrides)
		}
	}

	if payload.ApiAccess != nil && *payload.ApiAccess != user.ApiAccess {
		if isOwner && !*payload.ApiAccess {
			return nil, errors.New("the owner always keeps API access")
		}
		updates["api_access"] = *payload.ApiAccess
	}

	if payload.TelegramShopAccess != nil && *payload.TelegramShopAccess != user.TelegramShopAccess {
		updates["telegram_shop_access"] = *payload.TelegramShopAccess
	}

	if payload.RoleId > 0 && payload.RoleId != user.RoleId {
		if isOwner {
			return nil, errors.New("owner role cannot be changed")
		}
		if _, err := s.roleByID(db, payload.RoleId); err != nil {
			return nil, err
		}
		updates["role_id"] = payload.RoleId
	}

	if strings.TrimSpace(payload.Status) != "" {
		status := normalizeAdminStatus(payload.Status)
		if !validAdminStatus(status) {
			return nil, errors.New("invalid status")
		}
		if isOwner && status != model.AdminStatusActive {
			return nil, errors.New("owner account cannot be disabled")
		}
		updates["status"] = status
	}

	if len(updates) > 0 {
		if err := db.Model(&model.User{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return nil, err
		}
		newLimit := user.DataLimit
		if dl, ok := updates["data_limit"].(int64); ok {
			newLimit = dl
		}
		wasLimited := user.DataLimit > 0 && user.UsedBytes >= user.DataLimit
		isNowLimited := newLimit > 0 && user.UsedBytes >= newLimit
		if wasLimited && !isNowLimited {
			_, _ = s.ActivateAllDisabledOpenVPNUsers(id)
			_, _ = s.ActivateAllDisabledUsers(id)
		}
		_ = s.SyncAdminUsedBytes()
	}
	return s.Get(id)
}

// Delete removes an account; the owner account cannot be deleted.
func (s *AdminService) Delete(id int) error {
	if id <= 0 {
		return errors.New("invalid admin id")
	}
	db := database.GetDB()
	var user model.User
	if err := db.Where("id = ?", id).First(&user).Error; err != nil {
		return err
	}
	if role, _ := s.roleByID(db, user.RoleId); role != nil && role.OwnerRole {
		return errors.New("owner account cannot be deleted")
	}
	res := db.Where("id = ?", id).Delete(&model.User{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.New("admin not found")
	}
	return nil
}

// SetStatus enables or disables an account.
func (s *AdminService) SetStatus(id int, status string) (*AdminView, error) {
	if !validAdminStatus(status) {
		return nil, errors.New("invalid status")
	}
	db := database.GetDB()
	var user model.User
	if err := db.Where("id = ?", id).First(&user).Error; err != nil {
		return nil, err
	}
	if role, _ := s.roleByID(db, user.RoleId); role != nil && role.OwnerRole && status != model.AdminStatusActive {
		return nil, errors.New("owner account cannot be disabled")
	}
	if err := db.Model(&model.User{}).Where("id = ?", id).Update("status", status).Error; err != nil {
		return nil, err
	}
	return s.Get(id)
}

// EnsureOwnerRole backfills the owner role on the first account if it is unset.
// Exposed for the CLI/server bootstrap path.
func (s *AdminService) EnsureOwnerRole() error {
	db := database.GetDB()
	if db == nil {
		return errors.New("database is not initialized")
	}
	ownerID, err := s.ownerRoleID(db)
	if err != nil {
		return err
	}
	return db.Model(&model.User{}).
		Where("role_id = 0").
		Order("id ASC").
		Limit(1).
		Update("role_id", ownerID).Error
}

// ---- per-admin client operations -------------------------------------------

// clientEmailsByAdminID lists the emails of the clients an admin owns, with an
// optional enable filter. The admin must exist.
func (s *AdminService) clientEmailsByAdminID(tx *gorm.DB, id int, enabled *bool) ([]string, error) {
	if id <= 0 {
		return nil, errors.New("invalid admin id")
	}
	var existing model.User
	if err := tx.Where("id = ?", id).First(&existing).Error; err != nil {
		return nil, err
	}

	query := tx.Model(&model.ClientRecord{}).Where("owner_admin_id = ?", id)
	if enabled != nil {
		query = query.Where("enable = ?", *enabled)
	}

	var emails []string
	if err := query.Pluck("email", &emails).Error; err != nil {
		return nil, err
	}
	return emails, nil
}

// ResetUsage resets only the admin's own traffic quota. It captures
// the current aggregate of the admin's client counters as the new
// reset offset and zeroes used_bytes, so only traffic generated after
// this point counts against the admin's data limit. No client's
// counters (Xray, OpenVPN, L2TP/IKEv2 or OpenConnect) are touched.
// Clients are re-activated only when the admin was actually
// quota-limited before the reset; clients disabled for other reasons
// stay disabled.
func (s *AdminService) ResetUsage(id int) error {
	if id <= 0 {
		return errors.New("invalid admin id")
	}
	adminUsageMu.Lock()
	defer adminUsageMu.Unlock()
	db := database.GetDB()
	wasLimited := false
	err := db.Transaction(func(tx *gorm.DB) error {
		var user model.User
		if err := tx.Where("id = ?", id).First(&user).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.New("admin not found")
			}
			return err
		}
		used, _, err := adminUsageByOwner(tx)
		if err != nil {
			return err
		}
		aggregate := used[id]
		wasLimited = user.DataLimit > 0 &&
			adminQuotaUsed(aggregate, user.UsageResetOffset) >= user.DataLimit
		return tx.Model(&model.User{}).Where("id = ?", id).Updates(map[string]any{
			"usage_reset_offset": aggregate,
			"used_bytes":         0,
		}).Error
	})
	if err != nil {
		return err
	}
	if wasLimited {
		_, _ = s.activateQuotaDisabledOpenVPNUsers(id)
		_, _ = s.activateQuotaDisabledUsers(id)
	}
	return nil
}

// DisableAllActiveUsers disables every enabled client the admin owns.
func (s *AdminService) DisableAllActiveUsers(id int) (int64, error) {
	db := database.GetDB()
	enabled := true
	emails, err := s.clientEmailsByAdminID(db, id, &enabled)
	if err != nil {
		return 0, err
	}
	if len(emails) == 0 {
		return 0, nil
	}

	result, needRestart, err := (&core.ClientService{}).BulkSetEnable(&core.InboundService{}, emails, false)
	if needRestart {
		(&core.XrayService{}).SetToNeedRestart()
	}
	if err != nil {
		return int64(result.Changed), err
	}
	// A manual disable is not a quota disable: never auto re-activate.
	_ = db.Model(&model.ClientRecord{}).Where("owner_admin_id = ?", id).Update("quota_disabled", false).Error
	return int64(result.Changed), nil
}

// ActivateAllDisabledUsers enables every disabled client the admin owns.
func (s *AdminService) ActivateAllDisabledUsers(id int) (int64, error) {
	db := database.GetDB()
	disabled := false
	emails, err := s.clientEmailsByAdminID(db, id, &disabled)
	if err != nil {
		return 0, err
	}
	if len(emails) == 0 {
		return 0, nil
	}

	result, needRestart, err := (&core.ClientService{}).BulkSetEnable(&core.InboundService{}, emails, true)
	if needRestart {
		(&core.XrayService{}).SetToNeedRestart()
	}
	if err != nil {
		return int64(result.Changed), err
	}
	_ = db.Model(&model.ClientRecord{}).Where("owner_admin_id = ?", id).Update("quota_disabled", false).Error
	return int64(result.Changed), nil
}

// RemoveAllUsers deletes every client the admin owns.
func (s *AdminService) RemoveAllUsers(id int) (int, error) {
	db := database.GetDB()
	emails, err := s.clientEmailsByAdminID(db, id, nil)
	if err != nil {
		return 0, err
	}
	if len(emails) == 0 {
		return 0, nil
	}

	result, needRestart, err := (&core.ClientService{}).BulkDelete(&core.InboundService{}, emails, false)
	if needRestart {
		(&core.XrayService{}).SetToNeedRestart()
	}
	if err != nil {
		return result.Deleted, err
	}
	return result.Deleted, nil
}

// DisableAllActiveOpenVPNUsers disables every enabled OpenVPN client the admin owns
// and terminates their active connections.
func (s *AdminService) DisableAllActiveOpenVPNUsers(id int) (int64, error) {
	if id <= 0 {
		return 0, nil
	}
	db := database.GetDB()
	var users []model.OpenVPNUser
	if err := db.Where("owner_admin_id = ? AND enable = ?", id, true).Find(&users).Error; err != nil {
		return 0, err
	}
	if len(users) == 0 {
		return 0, nil
	}
	res := db.Model(&model.OpenVPNUser{}).Where("owner_admin_id = ? AND enable = ?", id, true).Updates(map[string]any{"enable": false, "quota_disabled": false})
	if res.Error != nil {
		return 0, res.Error
	}
	ovpn := &core.OpenVPNService{}
	for _, u := range users {
		_ = ovpn.KillClient(u.Name)
	}
	return res.RowsAffected, nil
}

// ActivateAllDisabledOpenVPNUsers enables every disabled OpenVPN client the admin owns.
func (s *AdminService) ActivateAllDisabledOpenVPNUsers(id int) (int64, error) {
	if id <= 0 {
		return 0, nil
	}
	db := database.GetDB()
	res := db.Model(&model.OpenVPNUser{}).Where("owner_admin_id = ? AND enable = ?", id, false).Updates(map[string]any{"enable": true, "quota_disabled": false})
	if res.Error != nil {
		return 0, res.Error
	}
	return res.RowsAffected, nil
}

// disableUsersForQuota disables the admin's enabled Xray clients because
// the admin hit the data limit, marking them quota_disabled so a later
// quota reset re-activates exactly these clients — not clients that
// were already disabled manually.
func (s *AdminService) disableUsersForQuota(id int) (int64, error) {
	db := database.GetDB()
	enabled := true
	emails, err := s.clientEmailsByAdminID(db, id, &enabled)
	if err != nil {
		return 0, err
	}
	if len(emails) == 0 {
		return 0, nil
	}
	result, needRestart, err := (&core.ClientService{}).BulkSetEnable(&core.InboundService{}, emails, false)
	if needRestart {
		(&core.XrayService{}).SetToNeedRestart()
	}
	if err != nil {
		return int64(result.Changed), err
	}
	if err := db.Model(&model.ClientRecord{}).
		Where("owner_admin_id = ? AND email IN ? AND enable = ?", id, emails, false).
		Update("quota_disabled", true).Error; err != nil {
		return int64(result.Changed), err
	}
	return int64(result.Changed), nil
}

// activateQuotaDisabledUsers re-activates only the clients the quota
// sweep disabled (quota_disabled), leaving manually disabled clients off.
func (s *AdminService) activateQuotaDisabledUsers(id int) (int64, error) {
	db := database.GetDB()
	var emails []string
	if err := db.Model(&model.ClientRecord{}).
		Where("owner_admin_id = ? AND quota_disabled = ? AND enable = ?", id, true, false).
		Pluck("email", &emails).Error; err != nil {
		return 0, err
	}
	if len(emails) == 0 {
		return 0, nil
	}
	result, needRestart, err := (&core.ClientService{}).BulkSetEnable(&core.InboundService{}, emails, true)
	if needRestart {
		(&core.XrayService{}).SetToNeedRestart()
	}
	if err != nil {
		return int64(result.Changed), err
	}
	_ = db.Model(&model.ClientRecord{}).
		Where("owner_admin_id = ? AND email IN ? AND enable = ?", id, emails, true).
		Update("quota_disabled", false).Error
	return int64(result.Changed), nil
}

// disableOpenVPNUsersForQuota is the OpenVPN counterpart of
// disableUsersForQuota.
func (s *AdminService) disableOpenVPNUsersForQuota(id int) (int64, error) {
	if id <= 0 {
		return 0, nil
	}
	db := database.GetDB()
	if !db.Migrator().HasTable(&model.OpenVPNUser{}) {
		return 0, nil
	}
	var users []model.OpenVPNUser
	if err := db.Where("owner_admin_id = ? AND enable = ?", id, true).Find(&users).Error; err != nil {
		return 0, err
	}
	if len(users) == 0 {
		return 0, nil
	}
	res := db.Model(&model.OpenVPNUser{}).
		Where("owner_admin_id = ? AND enable = ?", id, true).
		Updates(map[string]any{"enable": false, "quota_disabled": true})
	if res.Error != nil {
		return 0, res.Error
	}
	ovpn := &core.OpenVPNService{}
	for _, u := range users {
		_ = ovpn.KillClient(u.Name)
	}
	return res.RowsAffected, nil
}

// activateQuotaDisabledOpenVPNUsers re-activates only OpenVPN users the
// quota sweep disabled.
func (s *AdminService) activateQuotaDisabledOpenVPNUsers(id int) (int64, error) {
	if id <= 0 {
		return 0, nil
	}
	db := database.GetDB()
	if !db.Migrator().HasTable(&model.OpenVPNUser{}) {
		return 0, nil
	}
	res := db.Model(&model.OpenVPNUser{}).
		Where("owner_admin_id = ? AND quota_disabled = ? AND enable = ?", id, true, false).
		Updates(map[string]any{"enable": true, "quota_disabled": false})
	if res.Error != nil {
		return 0, res.Error
	}
	return res.RowsAffected, nil
}
