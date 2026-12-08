package service

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"

	"gorm.io/gorm"
)

// Module-only clients: customers that exist purely as VPN module rows
// (created from a module page, or detached from any Xray record). The
// Clients section is the panel's single registry, so these users are
// folded into the clients list and the record-addressed client actions
// (get / update / delete / bulk enable / bulk delete) fall back to the
// module rows when no Xray ClientRecord carries the identity.
//
// Identity resolution is the subscription layer's folding rule, shared
// with the attach/cascade code (moduleRowsForIdentity): a module row
// belongs to the identity when its sub_id matches, or its name/email
// matches the identity's subId, email or email-derived module name.
//
// Two projections of that rule exist, for two different jobs. The
// DISPLAY projection (moduleRowsForIdentity) keeps the two OpenVPN
// scopes strictly separate and takes the first row per kind; it backs
// the attach picker, edit-form hydration and subscription folding.
// The MANAGEMENT projection (resolveModuleIdentityAllScopes) takes
// every matching row of every kind in every scope; it backs the
// record-addressed get / update / delete / enable / reset-traffic
// flows and the scope gate in front of them, because those operate on
// the identity itself, not on one surface's view of it.

// moduleUserRow is one VPN module user row projected onto the fields
// the clients registry needs, regardless of which module table it came
// from. Kind is the module family ("openvpn" | "openconnect" |
// "ipsec"); an ipsec row serves both the ikev2 and l2tp kinds.
type moduleUserRow struct {
	Kind         string
	Name         string
	Email        string
	SubId        string
	Password     string
	Enable       bool
	TotalGB      int64 // GB units, as the module tables store it
	ExpiryTime   int64 // ms since epoch; 0 = never
	LimitIP      int
	Up           int64
	Down         int64
	OwnerAdminId int
	InboundIds   string // stored entitlement JSON
	SpeedLimit   int    // openconnect only
	CreatedAt    int64
	UpdatedAt    int64
}

func loadModuleUserRows(db *gorm.DB) ([]moduleUserRow, error) {
	out := []moduleUserRow{}
	var ovpn []model.OpenVPNUser
	if err := db.Find(&ovpn).Error; err != nil {
		return nil, err
	}
	for _, u := range ovpn {
		// The Clients page is a unified surface: only INBOUND-scope
		// OpenVPN users appear in it. Module-scope users belong to the
		// legacy module section alone.
		if u.EffectiveScope() != model.VpnScopeInbound {
			continue
		}
		out = append(out, moduleUserRow{
			Kind: "openvpn", Name: u.Name, Email: u.Email, SubId: u.SubId, Password: u.Password,
			Enable: u.Enable, TotalGB: u.TotalGB, ExpiryTime: u.ExpiryTime, LimitIP: u.LimitIP,
			Up: u.Up, Down: u.Down, OwnerAdminId: u.OwnerAdminId, InboundIds: u.InboundIds,
			CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
		})
	}
	var oc []model.OpenConnectUser
	if err := db.Find(&oc).Error; err != nil {
		return nil, err
	}
	for _, u := range oc {
		out = append(out, moduleUserRow{
			Kind: "openconnect", Name: u.Name, Email: u.Email, SubId: u.SubId, Password: u.Password,
			Enable: u.Enable, TotalGB: u.TotalGB, ExpiryTime: u.ExpiryTime, LimitIP: u.LimitIP,
			Up: u.Up, Down: u.Down, OwnerAdminId: u.OwnerAdminId, InboundIds: u.InboundIds, SpeedLimit: u.SpeedLimit,
			CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
		})
	}
	var l2tp []model.L2TPUser
	if err := db.Find(&l2tp).Error; err != nil {
		return nil, err
	}
	for _, u := range l2tp {
		out = append(out, moduleUserRow{
			Kind: "ipsec", Name: u.Name, Email: u.Email, SubId: u.SubId, Password: u.Password,
			Enable: u.Enable, TotalGB: u.TotalGB, ExpiryTime: u.ExpiryTime, LimitIP: u.LimitIP,
			Up: u.Up, Down: u.Down, OwnerAdminId: u.OwnerAdminId, InboundIds: u.InboundIds,
			CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
		})
	}
	return out, nil
}

// moduleRowVisible mirrors the ClientRecord scope rules for a module
// row: owner-scoped roles see only their own rows, and group- or
// Xray-inbound-restricted roles see none (a module row carries neither
// a group nor Xray inbound attachments it could be matched by).
func moduleRowVisible(scope ClientAccessScope, ownerAdminId int) bool {
	scope = normalizeClientAccessScope(scope)
	switch scope.Mode {
	case ClientAccessAll:
	case ClientAccessOwn:
		if ownerAdminId != scope.AdminID {
			return false
		}
	default:
		return false
	}
	if scope.RestrictGroups && !scope.AllowAllGroups {
		return false
	}
	if scope.RestrictInbounds && !scope.AllowAllInbounds {
		return false
	}
	return true
}

func visibleModuleUserRows(db *gorm.DB, scope ClientAccessScope) ([]moduleUserRow, error) {
	rows, err := loadModuleUserRows(db)
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, r := range rows {
		if moduleRowVisible(scope, r.OwnerAdminId) {
			out = append(out, r)
		}
	}
	return out, nil
}

// moduleIdentity is a set of module rows folded into one customer.
type moduleIdentity struct {
	Users []moduleUserRow
}

// identityKeys returns every key under which a module row can be
// matched to an identity: its sub_id, its name and its email.
func (r moduleUserRow) identityKeys() []string {
	keys := []string{}
	if r.SubId != "" {
		keys = append(keys, "sub:"+r.SubId)
	}
	if r.Name != "" {
		keys = append(keys, "name:"+r.Name)
	}
	if r.Email != "" {
		keys = append(keys, "email:"+r.Email)
	}
	return keys
}

// foldModuleIdentities groups module rows into customers using
// union-find over the shared keys (sub_id / name / email), the same
// folding the subscription layer applies.
func foldModuleIdentities(rows []moduleUserRow) []moduleIdentity {
	parent := make([]int, len(rows))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	owner := map[string]int{}
	for i, r := range rows {
		for _, k := range r.identityKeys() {
			if j, seen := owner[k]; seen {
				ri, rj := find(i), find(j)
				if ri != rj {
					parent[ri] = rj
				}
			} else {
				owner[k] = i
			}
		}
	}
	groups := map[int][]moduleUserRow{}
	order := []int{}
	for i, r := range rows {
		root := find(i)
		if _, ok := groups[root]; !ok {
			order = append(order, root)
		}
		groups[root] = append(groups[root], r)
	}
	out := make([]moduleIdentity, 0, len(order))
	for _, root := range order {
		out = append(out, moduleIdentity{Users: groups[root]})
	}
	return out
}

// Key is the row key the clients list addresses this identity by: the
// first module username in kind order (openvpn, openconnect, ipsec) —
// module usernames are unique per module and are what the admin
// recognises. Resolution accepts the key as name, email or sub_id.
func (id moduleIdentity) Key() string {
	for _, kind := range []string{"openvpn", "openconnect", "ipsec"} {
		for _, u := range id.Users {
			if u.Kind == kind && u.Name != "" {
				return u.Name
			}
		}
	}
	return ""
}

// SubId is the identity's shared subscription id (first non-empty).
func (id moduleIdentity) SubId() string {
	for _, u := range id.Users {
		if u.SubId != "" {
			return u.SubId
		}
	}
	return ""
}

// matchesRecord reports whether this module identity is the same
// customer as a ClientRecord, using the standing folding rule.
func (id moduleIdentity) matchesRecord(subId, email string) bool {
	derived := ModuleClientName(email, subId)
	for _, u := range id.Users {
		if subId != "" && u.SubId != "" && u.SubId == subId {
			return true
		}
		for _, candidate := range []string{subId, email, derived} {
			if candidate != "" && u.Name == candidate {
				return true
			}
		}
		for _, candidate := range []string{subId, email} {
			if candidate != "" && u.Email == candidate {
				return true
			}
		}
	}
	return false
}

// resolveModuleIdentityAllScopes finds EVERY module row belonging
// to the identity addressed by key (a clients-list row key: module
// username, email or sub_id), regardless of which panel surface owns
// the row. It is the resolver for identity MANAGEMENT — the
// record-addressed get / update / delete / enable / reset-traffic
// flows and the scope gate in front of them.
//
// It deliberately differs from the display resolver
// (moduleRowsForIdentity): display surfaces keep the two OpenVPN
// scopes strictly separate, but management operates on the identity
// itself. An
// identity whose only remnant is a module-scope OpenVPN row — a
// cert-adoption orphan with an empty entitlement that never folds
// into the Clients list — is invisible to the display resolver, and
// resolving existence through it made every management flow answer
// "client not found or not permitted" for such an identity, leaving
// the row (and its table-wide unique name) stuck on the panel
// forever: undeletable from the Clients page, and blocking
// re-creation of the same name. The matching is the delete
// resolver's (moduleRowsForDelete): the identity keys (sub_id /
// name / email), every row per kind, every OpenVPN scope.
// moduleUserRowsFromDelete converts the three per-kind row slices of
// moduleRowsForDelete into the flat management-resolver shape.
func moduleUserRowsFromDelete(ovpnRows []model.OpenVPNUser, ocRows []model.OpenConnectUser, l2tpRows []model.L2TPUser) []moduleUserRow {
	out := []moduleUserRow{}
	for i := range ovpnRows {
		u := &ovpnRows[i]
		out = append(out, moduleUserRow{
			Kind: "openvpn", Name: u.Name, Email: u.Email, SubId: u.SubId, Password: u.Password,
			Enable: u.Enable, TotalGB: u.TotalGB, ExpiryTime: u.ExpiryTime, LimitIP: u.LimitIP,
			Up: u.Up, Down: u.Down, OwnerAdminId: u.OwnerAdminId, InboundIds: u.InboundIds,
			CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
		})
	}
	for i := range ocRows {
		u := &ocRows[i]
		out = append(out, moduleUserRow{
			Kind: "openconnect", Name: u.Name, Email: u.Email, SubId: u.SubId, Password: u.Password,
			Enable: u.Enable, TotalGB: u.TotalGB, ExpiryTime: u.ExpiryTime, LimitIP: u.LimitIP,
			Up: u.Up, Down: u.Down, OwnerAdminId: u.OwnerAdminId, InboundIds: u.InboundIds, SpeedLimit: u.SpeedLimit,
			CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
		})
	}
	for i := range l2tpRows {
		u := &l2tpRows[i]
		out = append(out, moduleUserRow{
			Kind: "ipsec", Name: u.Name, Email: u.Email, SubId: u.SubId, Password: u.Password,
			Enable: u.Enable, TotalGB: u.TotalGB, ExpiryTime: u.ExpiryTime, LimitIP: u.LimitIP,
			Up: u.Up, Down: u.Down, OwnerAdminId: u.OwnerAdminId, InboundIds: u.InboundIds,
			CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
		})
	}
	return out
}

func resolveModuleIdentityAllScopes(key string) []moduleUserRow {
	ovpnRows, ocRows, l2tpRows := moduleRowsForDelete(key, key)
	return moduleUserRowsFromDelete(ovpnRows, ocRows, l2tpRows)
}

// ModuleIdentityInScope reports whether the identity addressed by
// key has module rows at all, and whether every one of them is
// visible under the scope. Existence is judged on the MANAGEMENT
// resolver (resolveModuleIdentityAllScopes): this gate fronts the
// record-addressed management handlers, so an identity whose only
// remnant is a module-scope orphan must exist here — and the scope
// verdict covers the full matched set, so a caller who cannot see
// every row of the identity is still refused.
func ModuleIdentityInScope(scope ClientAccessScope, key string) (exists bool, inScope bool) {
	rows := resolveModuleIdentityAllScopes(key)
	if len(rows) == 0 {
		return false, false
	}
	for _, r := range rows {
		if !moduleRowVisible(scope, r.OwnerAdminId) {
			return true, false
		}
	}
	return true, true
}

// ModuleClientView is the synthesized client view for a module-only
// identity, shaped for the record-addressed get/update flows.
type ModuleClientView struct {
	Key        string
	SubId      string
	Enable     bool
	TotalGB    int64 // bytes, the ClientRecord unit
	ExpiryTime int64
	LimitIP    int
	UsedBytes  int64
	OwnerId    int
}

// GetModuleClientView builds the view for a module-only identity.
// The view is a management surface, so it resolves through the
// all-scopes management resolver: an identity whose only remnant is
// a module-scope orphan still has a view (and can be edited).
func GetModuleClientView(key string) (*ModuleClientView, bool) {
	rows := resolveModuleIdentityAllScopes(key)
	if len(rows) == 0 {
		return nil, false
	}
	id := moduleIdentity{Users: rows}
	v := &ModuleClientView{Key: id.Key(), SubId: id.SubId(), OwnerId: rows[0].OwnerAdminId}
	if v.Key == "" {
		v.Key = key
	}
	var earliestExpiry int64
	for _, u := range rows {
		if u.Enable {
			v.Enable = true
		}
		if u.TotalGB > 0 {
			if b := u.TotalGB * (1024 * 1024 * 1024); b > v.TotalGB {
				v.TotalGB = b
			}
		}
		if u.ExpiryTime > 0 && (earliestExpiry == 0 || u.ExpiryTime < earliestExpiry) {
			earliestExpiry = u.ExpiryTime
		}
		if u.LimitIP > v.LimitIP {
			v.LimitIP = u.LimitIP
		}
		v.UsedBytes += u.Up + u.Down
	}
	v.ExpiryTime = earliestExpiry
	return v, true
}

// updateModuleRow applies plan/enable (and optionally a new password)
// to one module row through its own module service, so daemon-side
// state (ocpasswd, CCD, secrets files) stays in step with the row.
func updateModuleRow(u moduleUserRow, password string, totalGB, expiryMs int64, limitIp int, enable bool) error {
	switch u.Kind {
	case "openvpn":
		return NewOpenVPNService().UpdateClient(u.Name, password, totalGB, expiryMs, limitIp, enable)
	case "openconnect":
		return NewOpenConnectService().UpdateClientWithInbounds(u.Name, password, totalGB, expiryMs, limitIp, enable, u.InboundIds, u.SpeedLimit)
	case "ipsec":
		return NewL2TPService().UpdateClient(u.Name, password, totalGB, expiryMs, limitIp, enable)
	}
	return fmt.Errorf("unknown module kind %q", u.Kind)
}

// SetModuleIdentityEnable flips the enable flag on every module row of
// an identity (the clients-page toggle for a module-only row). It
// returns how many rows changed state. Resolution is the all-scopes
// management resolver: the toggle must reach an identity whose only
// remnant is a module-scope orphan, not answer "client not found".
func (s *UnifiedClientService) SetModuleIdentityEnable(key string, enable bool) (int, error) {
	rows := resolveModuleIdentityAllScopes(key)
	// D3: a unified client's OpenVPN row can be linked to the identity
	// only through the ClientRecord's sub_id (its name is a different
	// username and matches none of the key's aliases). Resolve the
	// record's sub_id too, so the flip reaches every row of the
	// identity — otherwise disabling the client leaves its IKEv2 SA
	// and L2TP PPP alive.
	if db := database.GetDB(); db != nil {
		var rec model.ClientRecord
		if err := db.Where("email = ?", key).First(&rec).Error; err == nil && rec.SubID != "" {
			rows = appendModuleRowsUnique(rows, resolveModuleIdentityAllScopes(rec.SubID))
		}
	}
	if len(rows) == 0 {
		// No module rows — normal for an Xray-only client. A no-op,
		// not an error: BulkSetEnable flips the module identity for
		// every record it flips.
		return 0, nil
	}
	changed := 0
	var errs []error
	for _, u := range rows {
		if u.Enable == enable {
			continue
		}
		if err := updateModuleRow(u, "", u.TotalGB, u.ExpiryTime, u.LimitIP, enable); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", u.Kind, err))
			continue
		}
		changed++
	}
	return changed, errors.Join(errs...)
}

// appendModuleRowsUnique appends src rows whose (kind, name) is not
// already in dst.
func appendModuleRowsUnique(dst, src []moduleUserRow) []moduleUserRow {
	seen := make(map[string]struct{}, len(dst))
	for _, u := range dst {
		seen[u.Kind+"\x00"+u.Name] = struct{}{}
	}
	for _, u := range src {
		k := u.Kind + "\x00" + u.Name
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		dst = append(dst, u)
	}
	return dst
}

// DeleteModuleIdentity removes every module row of an identity through
// the cascade path. It reports whether any row existed.
//
// Existence is checked with the DELETE resolver (moduleRowsForDelete),
// not the display resolver: an identity whose only remnant is a
// module-scope OpenVPN row — e.g. an orphan re-adopted from a leftover
// certificate, with an empty entitlement that never folds into the
// Clients list — is invisible to the display resolver, and the old
// code answered "client not found" for it, leaving the row (and its
// table-wide unique name) in place forever.
func (s *UnifiedClientService) DeleteModuleIdentity(key string) (bool, error) {
	ovpnRows, ocRows, l2tpRows := moduleRowsForDelete(key, key)
	if len(ovpnRows)+len(ocRows)+len(l2tpRows) == 0 {
		return false, nil
	}
	subId := ""
	for i := range ovpnRows {
		if ovpnRows[i].SubId != "" {
			subId = ovpnRows[i].SubId
			break
		}
	}
	if subId == "" {
		for i := range ocRows {
			if ocRows[i].SubId != "" {
				subId = ocRows[i].SubId
				break
			}
		}
	}
	if subId == "" {
		for i := range l2tpRows {
			if l2tpRows[i].SubId != "" {
				subId = l2tpRows[i].SubId
				break
			}
		}
	}
	if err := s.DeleteClientVpnAttachments(subId, key); err != nil {
		return true, err
	}
	return true, nil
}

// resetModuleRows zeroes the usage counters on the given module rows and
// drops their per-inbound traffic baselines, so the unified Inbounds page
// does not keep showing the pre-reset history on the next stats pass (the
// baseline resolver self-heals a baseline above the current counters, but
// dropping the stale rows keeps the stored state in step with the reset
// instead of relying on that repair).
func resetModuleRows(rows []moduleUserRow) error {
	if len(rows) == 0 {
		return nil
	}
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var errs []error
	for _, u := range rows {
		var err error
		switch u.Kind {
		case "openvpn":
			err = db.Model(&model.OpenVPNUser{}).Where("name = ?", u.Name).
				Updates(map[string]any{"up": 0, "down": 0}).Error
		case "openconnect":
			err = db.Model(&model.OpenConnectUser{}).Where("name = ?", u.Name).
				Updates(map[string]any{"up": 0, "down": 0}).Error
		case "ipsec":
			err = db.Model(&model.L2TPUser{}).Where("name = ?", u.Name).
				Updates(map[string]any{"up": 0, "down": 0}).Error
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		deleteVpnBaselinesForUser(moduleBaselineUserKind(u.Kind), u.Name)
	}
	return errors.Join(errs...)
}

// moduleBaselineUserKind maps a module row kind to the user-kind
// discriminator its traffic baselines are stored under (the IPsec kinds
// share one user table, hence one discriminator).
func moduleBaselineUserKind(kind string) string {
	switch kind {
	case "openvpn":
		return vpnBaselineUserOpenVPN
	case "openconnect":
		return vpnBaselineUserOpenConnect
	default:
		return vpnBaselineUserIPsec
	}
}

// ResetModuleIdentityTraffic zeroes the usage counters on every
// module row of an identity (the clients-page reset-traffic action
// for a module-only row). It reports whether any row existed.
// Resolution is the all-scopes management resolver, like the other
// management flows.
func (s *UnifiedClientService) ResetModuleIdentityTraffic(key string) (bool, error) {
	rows := resolveModuleIdentityAllScopes(key)
	if len(rows) == 0 {
		return false, nil
	}
	return true, resetModuleRows(rows)
}

// ResetModuleIdentityTrafficForRecord zeroes the usage counters on every
// module row of a record-backed identity, resolved with the record's
// (subId, email) pair — the same matcher the Clients-page fold uses —
// so rows whose name is the derived module name (not the email) are
// reached too. It reports whether any row existed.
func (s *UnifiedClientService) ResetModuleIdentityTrafficForRecord(subId, email string) (bool, error) {
	if subId == "" {
		subId = email
	}
	if subId == "" {
		return false, nil
	}
	ovpnRows, ocRows, l2tpRows := moduleRowsForDelete(subId, email)
	rows := moduleUserRowsFromDelete(ovpnRows, ocRows, l2tpRows)
	if len(rows) == 0 {
		return false, nil
	}
	return true, resetModuleRows(rows)
}

// ResetAllModuleIdentityTraffic zeroes the usage counters on every VPN
// module row (the counterpart of the global reset-all-traffics action,
// which zeroes every Xray row) and drops every per-inbound traffic
// baseline, so no inbound row keeps showing pre-reset history.
func (s *UnifiedClientService) ResetAllModuleIdentityTraffic() error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var errs []error
	for _, m := range []any{&model.OpenVPNUser{}, &model.OpenConnectUser{}, &model.L2TPUser{}} {
		if err := db.Model(m).Where("1 = 1").
			Updates(map[string]any{"up": 0, "down": 0}).Error; err != nil {
			errs = append(errs, err)
		}
	}
	if err := db.Where("1 = 1").Delete(&model.VpnInboundTrafficBaseline{}).Error; err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// UpdateModuleOnlyClient applies an edit-form submission to a
// module-only identity: the attachment selection syncs first (kinds
// represented in the payload), then the surviving rows receive the
// submitted plan and enable flag through their module services, and an
// explicit OpenVPN password is applied when submitted. There is no
// Xray record to update — the module rows ARE the client.
//
// The identity itself resolves through the all-scopes management
// resolver, so an edit lands on an identity whose only remnant is a
// module-scope orphan. The attachment SYNC inside keeps the display
// resolver (SyncClientVpnAttachments / moduleRowsForIdentity):
// entitlement changes stay on the unified surface, exactly like the
// attach picker and the edit-form hydration that produced the
// selection — an orphan has no unified attachments to sync, and the
// plan/enable application below still reaches its row.
func (s *UnifiedClientService) UpdateModuleOnlyClient(key string, totalBytes, expiryMs int64, limitIp int, enable bool, sel *ClientVpnInboundSelection, creds *ClientVpnCredentials, ownerAdminId int) error {
	rows := resolveModuleIdentityAllScopes(key)
	if len(rows) == 0 {
		return errors.New("client not found")
	}
	id := moduleIdentity{Users: rows}
	subId := id.SubId()
	if subId == "" {
		subId = key
	}
	if sel != nil {
		if err := s.SyncClientVpnAttachments(subId, key, sel, creds, totalBytes, expiryMs, limitIp, ownerAdminId); err != nil {
			return err
		}
	}
	rows = resolveModuleIdentityAllScopes(key)
	totalGB := moduleGBFromBytes(totalBytes)
	expiry := moduleExpiryFromClient(expiryMs)
	var errs []error
	for _, u := range rows {
		password := ""
		certOnly := false
		if u.Kind == "openvpn" {
			if oc := creds.OpenVPNOrNil(); oc != nil {
				if oc.Password != "" {
					password = oc.Password
				}
				certOnly = oc.CertOnly
			}
		}
		if u.TotalGB == totalGB && u.ExpiryTime == expiry && u.LimitIP == limitIp && u.Enable == enable && password == "" && !certOnly {
			continue
		}
		if err := updateModuleRow(u, password, totalGB, expiry, limitIp, enable); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", u.Kind, err))
			continue
		}
		if certOnly {
			// Explicit certificate-only switch (fixed13): marker set,
			// stored password cleared. (When a selection was submitted
			// the sync above already applied this; repeating it is
			// idempotent.)
			if err := NewOpenVPNService().SetClientCertOnly(u.Name, true); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", u.Kind, err))
			}
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Clients-list merge: fold module identities into the paged clients list.
// ---------------------------------------------------------------------------

// moduleIdentityBadges resolves an identity's VPN inbound badges
// (kind + registry remark) from its module rows' entitlements.
func moduleIdentityBadges(users []moduleUserRow, registry []model.VpnInbound) []ClientVpnAttachment {
	byId := make(map[int]model.VpnInbound, len(registry))
	for _, ib := range registry {
		byId[ib.Id] = ib
	}
	seen := map[string]bool{}
	out := []ClientVpnAttachment{}
	add := func(kind string, ids []int) {
		for _, id := range ids {
			key := kind + ":" + fmt.Sprint(id)
			if seen[key] {
				continue
			}
			seen[key] = true
			remark := ""
			if ib, ok := byId[id]; ok {
				remark = ib.Remark
				if remark == "" {
					remark = ib.Name
				}
			}
			out = append(out, ClientVpnAttachment{Kind: kind, InboundId: id, Remark: remark})
		}
	}
	for _, u := range users {
		switch u.Kind {
		case "openvpn":
			add(model.VpnInboundKindOpenVPN, EntitledInboundIds(u.InboundIds, model.VpnInboundKindOpenVPN, registry))
		case "openconnect":
			add(model.VpnInboundKindOpenConnect, EntitledInboundIds(u.InboundIds, model.VpnInboundKindOpenConnect, registry))
		case "ipsec":
			add(model.VpnInboundKindIKEv2, EntitledInboundIds(u.InboundIds, model.VpnInboundKindIKEv2, registry))
			add(model.VpnInboundKindL2TP, EntitledInboundIds(u.InboundIds, model.VpnInboundKindL2TP, registry))
		}
	}
	return out
}

// syntheticClientRow builds the clients-list row for a module-only
// identity. Plan fields fold the way the subscription layer folds
// them: the largest positive quota wins, the earliest expiry wins.
func syntheticClientRow(id moduleIdentity, registry []model.VpnInbound) ClientSlim {
	row := ClientSlim{
		Email:          id.Key(),
		SubID:          id.SubId(),
		InboundIds:     []int{},
		ModuleOnly:     true,
		VpnAttachments: moduleIdentityBadges(id.Users, registry),
	}
	var up, down int64
	var earliestExpiry, minCreated, maxUpdated int64
	for i, u := range id.Users {
		if u.Enable {
			row.Enable = true
		}
		if b := u.TotalGB * (1024 * 1024 * 1024); b > row.TotalGB {
			row.TotalGB = b
		}
		if u.ExpiryTime > 0 && (earliestExpiry == 0 || u.ExpiryTime < earliestExpiry) {
			earliestExpiry = u.ExpiryTime
		}
		if u.LimitIP > row.LimitIP {
			row.LimitIP = u.LimitIP
		}
		if i == 0 || u.OwnerAdminId != 0 {
			row.OwnerAdminId = int64(u.OwnerAdminId)
		}
		up += u.Up
		down += u.Down
		if u.CreatedAt > 0 && (minCreated == 0 || u.CreatedAt < minCreated) {
			minCreated = u.CreatedAt
		}
		if u.UpdatedAt > maxUpdated {
			maxUpdated = u.UpdatedAt
		}
	}
	row.ExpiryTime = earliestExpiry
	row.CreatedAt = minCreated
	row.UpdatedAt = maxUpdated
	row.Traffic = &xray.ClientTraffic{Email: row.Email, Up: up, Down: down}
	return row
}

// foldModuleIdentityIntoRow folds a module identity's usage and plan
// into a clients-list record row, with the SAME semantics the
// subscription layer applies (internal/sub foldModuleUsage): usage is
// the SUM of the Xray counters and every module row's counters, the
// combined limit is the largest positive limit (module rows replicate
// one purchased plan, so limits never sum), and the combined expiry is
// the earliest positive one. Before this fold existed, the merged list
// attached only the VPN badges to a matched record and left its
// Traffic at the Xray-only counters — so a customer whose traffic was
// all OpenVPN showed zero usage in the Clients view while the
// subscription page and /info reported it (and the SQL summary judged
// the record's bucket by the Xray counters alone).
func foldModuleIdentityIntoRow(row *ClientSlim, users []moduleUserRow) {
	var up, down int64
	for _, u := range users {
		up += u.Up
		down += u.Down
		if b := u.TotalGB * (1024 * 1024 * 1024); b > row.TotalGB {
			row.TotalGB = b
		}
		if u.ExpiryTime > 0 && (row.ExpiryTime == 0 || u.ExpiryTime < row.ExpiryTime) {
			row.ExpiryTime = u.ExpiryTime
		}
	}
	if up == 0 && down == 0 {
		return
	}
	if row.Traffic == nil {
		row.Traffic = &xray.ClientTraffic{Email: row.Email}
	}
	row.Traffic.Up += up
	row.Traffic.Down += down
}

// FoldModuleUsageIntoClientTraffics adds each identity's VPN module usage
// onto the Xray client_traffics rows the websocket client-stats broadcast
// ships, with the same folding the REST clients list applies (see
// listPagedMerged / foldModuleIdentityIntoRow). Without it the broadcast
// carries Xray-only zeros for a VPN-heavy identity, and the Clients
// page's live merge (useClients.applyClientStatsEvent) overwrites the
// folded REST totals with those zeros — the usage visibly drops to 0 on
// every 5s broadcast and comes back on the next REST refetch, while the
// database counters never move. Each folded identity lands on at most
// one broadcast row (the consumed guard), mirroring the list; rows with
// no matching identity are left untouched. Best-effort: a load failure
// leaves the rows Xray-only rather than failing the broadcast.
func (s *UnifiedClientService) FoldModuleUsageIntoClientTraffics(traffics []*xray.ClientTraffic) {
	if len(traffics) == 0 {
		return
	}
	db := database.GetDB()
	if db == nil {
		return
	}
	rows, err := loadModuleUserRows(db)
	if err != nil || len(rows) == 0 {
		return
	}
	identities := foldModuleIdentities(rows)
	emails := make([]string, 0, len(traffics))
	for _, ct := range traffics {
		if ct != nil && ct.Email != "" {
			emails = append(emails, ct.Email)
		}
	}
	if len(emails) == 0 {
		return
	}
	subByEmail := make(map[string]string, len(emails))
	var records []model.ClientRecord
	if err := db.Select("email", "sub_id").Where("email IN ?", emails).Find(&records).Error; err != nil {
		logger.Warningf("client stats fold: load records: %v", err)
		return
	}
	for _, rec := range records {
		subByEmail[rec.Email] = rec.SubID
	}
	consumed := make([]bool, len(identities))
	for _, ct := range traffics {
		if ct == nil || ct.Email == "" {
			continue
		}
		for j, id := range identities {
			if consumed[j] || !id.matchesRecord(subByEmail[ct.Email], ct.Email) {
				continue
			}
			consumed[j] = true
			var up, down int64
			for _, u := range id.Users {
				up += u.Up
				down += u.Down
			}
			ct.Up += up
			ct.Down += down
			break
		}
	}
}

// adjustSummaryForFoldedRecords re-judges the summary buckets of the
// records folded with module identities. The SQL summary saw only the
// Xray counters, so a record depleted (or near depletion) through
// module usage alone was counted as active. Only records an identity
// actually folds onto are re-judged, using moduleBucket — the same
// expressions the SQL summary uses — before and after the fold.
func adjustSummaryForFoldedRecords(q clientQuery, summary ClientsSummary, identities []moduleIdentity, expireDiffMs, trafficDiffBytes int64) ClientsSummary {
	if len(identities) == 0 {
		return summary
	}
	keySet := map[string]bool{}
	for _, id := range identities {
		for _, u := range id.Users {
			for _, k := range []string{u.SubId, u.Name, u.Email} {
				if k != "" {
					keySet[k] = true
				}
			}
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	var records []model.ClientRecord
	if err := applyClientAccessScope(q.db.Model(&model.ClientRecord{}), q.scope).
		Where("sub_id IN ? OR email IN ?", keys, keys).Find(&records).Error; err != nil || len(records) == 0 {
		return summary
	}
	emails := make([]string, 0, len(records))
	for _, r := range records {
		if r.Email != "" {
			emails = append(emails, r.Email)
		}
	}
	trafficByEmail := map[string]*xray.ClientTraffic{}
	if len(emails) > 0 {
		var stats []xray.ClientTraffic
		if err := q.db.Where("email IN ?", emails).Find(&stats).Error; err == nil {
			overlayGlobalTrafficValues(q.db, stats)
			for i := range stats {
				trafficByEmail[stats[i].Email] = &stats[i]
			}
		}
	}
	move := func(email, from, to string) {
		if from == to {
			return
		}
		dec := func(bucket string) {
			switch bucket {
			case "active":
				summary.Active--
			case "depleted":
				summary.DepletedCount--
			case "expiring":
				summary.ExpiringCount--
			case "deactive":
				summary.DeactiveCount--
			}
		}
		inc := func(bucket string) {
			switch bucket {
			case "active":
				summary.Active++
			case "depleted":
				summary.DepletedCount++
			case "expiring":
				summary.ExpiringCount++
			case "deactive":
				summary.DeactiveCount++
			}
		}
		removeFrom := func(list *[]string) {
			l := *list
			for i, e := range l {
				if e == email {
					*list = append(l[:i:i], l[i+1:]...)
					return
				}
			}
		}
		appendTo := func(list *[]string) {
			if len(*list) < clientSummaryEmailCap {
				*list = append(*list, email)
			}
		}
		dec(from)
		switch from {
		case "depleted":
			removeFrom(&summary.Depleted)
		case "expiring":
			removeFrom(&summary.Expiring)
		case "deactive":
			removeFrom(&summary.Deactive)
		}
		inc(to)
		switch to {
		case "depleted":
			appendTo(&summary.Depleted)
		case "expiring":
			appendTo(&summary.Expiring)
		case "deactive":
			appendTo(&summary.Deactive)
		}
	}
	for _, rec := range records {
		var matched *moduleIdentity
		for j := range identities {
			if identities[j].matchesRecord(rec.SubID, rec.Email) {
				matched = &identities[j]
				break
			}
		}
		if matched == nil {
			continue
		}
		row := toClientSlim(ClientWithAttachments{ClientRecord: rec, Traffic: trafficByEmail[rec.Email]})
		before := moduleBucket(row, q.nowMs, expireDiffMs, trafficDiffBytes)
		foldModuleIdentityIntoRow(&row, matched.Users)
		after := moduleBucket(row, q.nowMs, expireDiffMs, trafficDiffBytes)
		move(rec.Email, before, after)
	}
	return summary
}

// liveModuleSessionNames returns the module usernames with a live
// session, keyed "kind:lower(name)". Two module families keep a
// database session table the panel itself maintains: OpenVPN
// (open_vpn_sessions — one row per live daemon session, pruned by
// OpenVPNService.SyncTrafficAndEnforceLimits when the session ends)
// and L2TP/IPsec (l2tp_sessions with ended = false — the same signal
// the L2TP status page reads). OpenConnect keeps no such table; its
// only live signal is an occtl exec per inbound, which the polled
// clients list cannot afford, so OpenConnect online state is not
// folded here.
func liveModuleSessionNames(db *gorm.DB) map[string]bool {
	out := map[string]bool{}
	var ovpn []model.OpenVPNSession
	if err := db.Find(&ovpn).Error; err == nil {
		for _, s := range ovpn {
			if s.Name != "" {
				out["openvpn:"+strings.ToLower(s.Name)] = true
			}
		}
	}
	var l2tp []model.L2TPSession
	if err := db.Where("ended = ?", false).Find(&l2tp).Error; err == nil {
		for _, s := range l2tp {
			if s.Name != "" {
				out["ipsec:"+strings.ToLower(s.Name)] = true
			}
		}
	}
	return out
}

// moduleIdentityOnline reports whether any row of the identity has a
// live session in the set liveModuleSessionNames returns.
func moduleIdentityOnline(id moduleIdentity, sessions map[string]bool) bool {
	for _, u := range id.Users {
		if u.Name != "" && sessions[u.Kind+":"+strings.ToLower(u.Name)] {
			return true
		}
	}
	return false
}

// resolveModuleOnlineKeys maps module identities with a live VPN
// session onto clients-list row keys: a folded identity contributes
// its Xray record's email (the row the Clients page renders for it),
// a module-only identity contributes its module key. The record emails
// are returned separately because ListPaged feeds them into the SQL
// online set, while module-only keys are matched against the synthetic
// rows the merged path appends in Go.
func resolveModuleOnlineKeys(db *gorm.DB, rows []moduleUserRow) (recordEmails, rowKeys []string) {
	sessions := liveModuleSessionNames(db)
	if len(sessions) == 0 {
		return nil, nil
	}
	identities := foldModuleIdentities(rows)
	online := make([]moduleIdentity, 0, len(identities))
	for _, id := range identities {
		if moduleIdentityOnline(id, sessions) {
			online = append(online, id)
		}
	}
	if len(online) == 0 {
		return nil, nil
	}
	var records []model.ClientRecord
	_ = db.Model(&model.ClientRecord{}).Select("email", "sub_id").Find(&records).Error
	for _, id := range online {
		email := ""
		for _, rec := range records {
			if id.matchesRecord(rec.SubID, rec.Email) {
				email = rec.Email
				break
			}
		}
		if email != "" {
			recordEmails = append(recordEmails, email)
		} else if key := id.Key(); key != "" {
			rowKeys = append(rowKeys, key)
		}
	}
	return recordEmails, rowKeys
}

// ModuleOnlineRowKeys returns the clients-list row keys of every
// module identity with a live OpenVPN or L2TP session: the folded
// record's email, or the module-only identity's key. It backs the
// /clients/onlines endpoint, whose payload the Clients page checks
// row-by-row for the online dot.
func ModuleOnlineRowKeys() []string {
	db := database.GetDB()
	if db == nil {
		return nil
	}
	rows, err := loadModuleUserRows(db)
	if err != nil {
		return nil
	}
	recordEmails, rowKeys := resolveModuleOnlineKeys(db, rows)
	return append(recordEmails, rowKeys...)
}

// moduleBucket classifies a synthesized row with the same expressions
// the SQL summary uses (depleted / expiring / deactive / active).
func moduleBucket(row ClientSlim, nowMs, expireDiffMs, trafficDiffBytes int64) string {
	used := int64(0)
	if row.Traffic != nil {
		used = row.Traffic.Up + row.Traffic.Down
	}
	depleted := (row.TotalGB > 0 && used >= row.TotalGB) ||
		(row.ExpiryTime > 0 && row.ExpiryTime <= nowMs)
	if depleted {
		return "depleted"
	}
	if !row.Enable {
		return "deactive"
	}
	near := (row.ExpiryTime > 0 && row.ExpiryTime-nowMs < expireDiffMs) ||
		(row.TotalGB > 0 && row.TotalGB-used < trafficDiffBytes)
	if near {
		return "expiring"
	}
	return "active"
}

// moduleRowMatchesFilters applies the clients-page filters to a
// synthesized row in Go. Filters a module row cannot satisfy (group,
// Xray protocol/inbound, telegram id, comment) exclude it, mirroring
// how the SQL scope treats rows that cannot match.
func moduleRowMatchesFilters(row ClientSlim, id moduleIdentity, params ClientPageParams, nowMs, expireDiffMs, trafficDiffBytes int64, onlineKeys map[string]bool) bool {
	if needle := strings.ToLower(strings.TrimSpace(params.Search)); needle != "" {
		hay := []string{strings.ToLower(row.Email), strings.ToLower(row.SubID)}
		for _, u := range id.Users {
			hay = append(hay, strings.ToLower(u.Name), strings.ToLower(u.Email))
		}
		found := false
		for _, h := range hay {
			if h != "" && strings.Contains(h, needle) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if params.Filter != "" {
		bucket := moduleBucket(row, nowMs, expireDiffMs, trafficDiffBytes)
		matched := false
		for _, f := range strings.Split(params.Filter, ",") {
			f = strings.TrimSpace(f)
			if f == bucket {
				matched = true
			}
			// The SQL online bucket is (enabled AND email IN onlines);
			// a synthetic row is its identity's key in the module
			// online set.
			if f == "online" && row.Enable && onlineKeys[row.Email] {
				matched = true
			}
		}
		if !matched {
			return false
		}
	}
	if strings.TrimSpace(params.Group) != "" || strings.TrimSpace(params.Protocol) != "" || strings.TrimSpace(params.Inbound) != "" {
		return false
	}
	if params.ExpiryFrom > 0 || params.ExpiryTo > 0 {
		if row.ExpiryTime <= 0 {
			return false
		}
		if params.ExpiryFrom > 0 && row.ExpiryTime < params.ExpiryFrom {
			return false
		}
		if params.ExpiryTo > 0 && row.ExpiryTime > params.ExpiryTo {
			return false
		}
	}
	used := int64(0)
	if row.Traffic != nil {
		used = row.Traffic.Up + row.Traffic.Down
	}
	if params.UsageFrom > 0 && used < params.UsageFrom {
		return false
	}
	if params.UsageTo > 0 && used > params.UsageTo {
		return false
	}
	if params.AutoRenew == "on" {
		return false
	}
	if params.HasTgID == "yes" || params.HasComment == "yes" {
		return false
	}
	return true
}

// listPagedMerged is ListPaged's path when visible module users
// exist: the full filtered record set is loaded, module identities are
// folded onto matching records (badges only) or appended as synthetic
// rows, and the merged set is sorted and paged in Go. The summary —
// computed over the whole visible set, like the SQL path — gains the
// module-only identities so the header counters count every client.
func (s *ClientService) listPagedMerged(q clientQuery, params ClientPageParams, onlines []string, total, filtered int64, summary ClientsSummary, groups []string, moduleRows []moduleUserRow, page, pageSize int, expireDiffMs, trafficDiffBytes int64, onlineModuleKeys map[string]bool) (*ClientPageResponse, error) {
	records := []ClientSlim{}
	if filtered > 0 {
		var err error
		records, err = q.pageRows(params, onlines, 0, int(filtered))
		if err != nil {
			return nil, err
		}
	}

	registry, _ := (&VpnInboundService{}).ListInboundsScoped("", model.VpnScopeInbound)
	identities := foldModuleIdentities(moduleRows)
	nowMs := time.Now().UnixMilli()

	// The SQL summary judged folded records by their Xray counters
	// alone; re-judge their buckets on the combined counters.
	summary = adjustSummaryForFoldedRecords(q, summary, identities, expireDiffMs, trafficDiffBytes)

	consumed := make([]bool, len(identities))
	for i := range records {
		for j, id := range identities {
			if consumed[j] || !id.matchesRecord(records[i].SubID, records[i].Email) {
				continue
			}
			consumed[j] = true
			records[i].VpnAttachments = append(records[i].VpnAttachments, moduleIdentityBadges(id.Users, registry)...)
			// Fold the identity's module usage/plan into the record
			// row, with the subscription fold's semantics — badges
			// alone left the row showing Xray-only traffic.
			foldModuleIdentityIntoRow(&records[i], id.Users)
		}
	}

	syntheticAll := []ClientSlim{}
	syntheticFiltered := []ClientSlim{}
	for j, id := range identities {
		if consumed[j] {
			continue
		}
		row := syntheticClientRow(id, registry)
		syntheticAll = append(syntheticAll, row)

		// The summary covers the whole visible set (unfiltered), like
		// the SQL path.
		switch moduleBucket(row, nowMs, expireDiffMs, trafficDiffBytes) {
		case "active":
			summary.Active++
		case "depleted":
			summary.DepletedCount++
			if len(summary.Depleted) < clientSummaryEmailCap {
				summary.Depleted = append(summary.Depleted, row.Email)
			}
		case "expiring":
			summary.ExpiringCount++
			if len(summary.Expiring) < clientSummaryEmailCap {
				summary.Expiring = append(summary.Expiring, row.Email)
			}
		case "deactive":
			summary.DeactiveCount++
			if len(summary.Deactive) < clientSummaryEmailCap {
				summary.Deactive = append(summary.Deactive, row.Email)
			}
		}

		// A module-only identity with a live VPN session is online,
		// like a record in the Xray online set (which the SQL summary
		// already counted, via the augmented onlines ListPaged passes).
		if row.Enable && onlineModuleKeys[row.Email] {
			summary.OnlineCount++
			if len(summary.Online) < clientSummaryEmailCap {
				summary.Online = append(summary.Online, row.Email)
			}
		}

		if moduleRowMatchesFilters(row, id, params, nowMs, expireDiffMs, trafficDiffBytes, onlineModuleKeys) {
			syntheticFiltered = append(syntheticFiltered, row)
		}
	}
	summary.Total += len(syntheticAll)

	merged := make([]ClientSlim, 0, len(records)+len(syntheticFiltered))
	merged = append(merged, records...)
	if params.Sort != "" {
		merged = append(merged, syntheticFiltered...)
		sortMergedClients(merged, params)
	} else {
		sort.SliceStable(syntheticFiltered, func(a, b int) bool {
			if syntheticFiltered[a].CreatedAt != syntheticFiltered[b].CreatedAt {
				return syntheticFiltered[a].CreatedAt < syntheticFiltered[b].CreatedAt
			}
			return syntheticFiltered[a].Email < syntheticFiltered[b].Email
		})
		merged = append(merged, syntheticFiltered...)
	}

	mergedFiltered := int64(len(merged))
	items := []ClientSlim{}
	offset := (page - 1) * pageSize
	if offset < len(merged) {
		end := offset + pageSize
		if end > len(merged) {
			end = len(merged)
		}
		items = merged[offset:end]
	}

	return &ClientPageResponse{
		Items:    items,
		Total:    int(total) + len(syntheticAll),
		Filtered: int(mergedFiltered),
		Page:     page,
		PageSize: pageSize,
		Summary:  summary,
		Groups:   groups,
	}, nil
}

// sortMergedClients orders the merged list for an explicit sort key,
// mirroring the SQL ordering closely enough for a mixed list (the
// never-expires sentinel sorts last ascending, first descending).
func sortMergedClients(rows []ClientSlim, params ClientPageParams) {
	// The frontend sends Ant Design's "descend" value, while some API
	// callers use the shorter "desc" spelling. Accept both so merged
	// Xray+VPN rows follow the requested direction as the SQL path does.
	desc := strings.EqualFold(params.Order, "desc") || strings.EqualFold(params.Order, "descend")
	used := func(r ClientSlim) int64 {
		if r.Traffic == nil {
			return 0
		}
		return r.Traffic.Up + r.Traffic.Down
	}
	less := func(a, b ClientSlim) bool { return false }
	switch params.Sort {
	case "email":
		less = func(a, b ClientSlim) bool { return strings.ToLower(a.Email) < strings.ToLower(b.Email) }
	case "enable":
		less = func(a, b ClientSlim) bool { return !a.Enable && b.Enable }
	case "traffic":
		less = func(a, b ClientSlim) bool { return used(a) < used(b) }
	case "expiryTime":
		less = func(a, b ClientSlim) bool {
			ea, eb := a.ExpiryTime, b.ExpiryTime
			if ea == 0 {
				ea = int64(1) << 62
			}
			if eb == 0 {
				eb = int64(1) << 62
			}
			return ea < eb
		}
	case "createdAt":
		less = func(a, b ClientSlim) bool { return a.CreatedAt < b.CreatedAt }
	case "updatedAt":
		less = func(a, b ClientSlim) bool { return a.UpdatedAt < b.UpdatedAt }
	case "inboundIds":
		less = func(a, b ClientSlim) bool {
			return len(a.InboundIds)+len(a.VpnAttachments) < len(b.InboundIds)+len(b.VpnAttachments)
		}
	default:
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if desc {
			return less(rows[j], rows[i])
		}
		return less(rows[i], rows[j])
	})
}
