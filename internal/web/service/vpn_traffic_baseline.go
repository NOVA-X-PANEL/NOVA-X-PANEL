package service

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
)

// Per-inbound traffic baselines (see model.VpnInboundTrafficBaseline):
// the unified Inbounds page shows, per VPN registry row, only the usage
// its entitled users accrued WHILE entitled to it. The raw user
// counters are cumulative for the user's whole lifetime and are never
// touched by anything in this file — baselines are display state for
// the row projection only.
//
// Maintenance points, all best-effort (a baseline failure must never
// fail the operation that triggered it; the stats resolver self-heals
// anything missed):
//   - inbound created      → entitled users baselined at current counters
//   - entitlement gained   → baseline at current counters (module setters)
//   - entitlement lost     → baseline row dropped (module setters)
//   - user created         → baselines at zero for the entitled set
//   - default promoted     → fallback users baselined on the successor
//   - inbound deleted      → its baselines are discarded
//   - inbound traffic reset → baselines follow the zeroed counters
//
// User-table discriminators stored in the baseline rows. The IPsec
// kinds share one user table, hence one discriminator for both.
const (
	vpnBaselineUserOpenVPN     = "openvpn"
	vpnBaselineUserOpenConnect = "openconnect"
	vpnBaselineUserIPsec       = "l2tp"
)

// vpnBaselineUserKind maps an inbound kind to the user table its
// accounts live in.
func vpnBaselineUserKind(inboundKind string) string {
	switch inboundKind {
	case model.VpnInboundKindOpenVPN:
		return vpnBaselineUserOpenVPN
	case model.VpnInboundKindOpenConnect:
		return vpnBaselineUserOpenConnect
	default:
		return vpnBaselineUserIPsec
	}
}

// vpnBaselineKinds lists the inbound kinds a user table's stored
// entitlement resolves against.
func vpnBaselineKinds(userKind string) []string {
	switch userKind {
	case vpnBaselineUserOpenVPN:
		return []string{model.VpnInboundKindOpenVPN}
	case vpnBaselineUserOpenConnect:
		return []string{model.VpnInboundKindOpenConnect}
	default:
		return []string{model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP}
	}
}

type vpnBaselineKey struct {
	inboundId int
	userKind  string
	userName  string
}

func upsertVpnBaseline(db *gorm.DB, inboundId int, userKind, userName string, up, down int64) error {
	row := &model.VpnInboundTrafficBaseline{
		InboundId: inboundId,
		UserKind:  userKind,
		UserName:  userName,
		Up:        up,
		Down:      down,
	}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "inbound_id"}, {Name: "user_kind"}, {Name: "user_name"}},
		DoUpdates: clause.AssignmentColumns([]string{"up", "down", "updated_at"}),
	}).Create(row).Error
}

func deleteVpnBaseline(db *gorm.DB, inboundId int, userKind, userName string) error {
	return db.Where("inbound_id = ? AND user_kind = ? AND user_name = ?",
		inboundId, userKind, userName).
		Delete(&model.VpnInboundTrafficBaseline{}).Error
}

// deleteVpnBaselinesForUser drops every per-inbound traffic baseline of
// one module user (all inbounds of their kind). Called when the user's
// counters are reset to zero: the next stats pass re-creates the missing
// baselines at the current (zero) counters, so no inbound row keeps
// showing the pre-reset history. Best-effort by design, like the other
// baseline maintenance hooks — a missed drop is repaired by the
// resolver's self-heal on the next pass.
func deleteVpnBaselinesForUser(userKind, userName string) {
	db := database.GetDB()
	if db == nil || userKind == "" || userName == "" {
		return
	}
	if err := db.Where("user_kind = ? AND user_name = ?", userKind, userName).
		Delete(&model.VpnInboundTrafficBaseline{}).Error; err != nil {
		logger.Warningf("vpn baselines: drop for %s/%s: %v", userKind, userName, err)
	}
}

// deleteVpnBaselinesForInbound discards every baseline of an inbound
// (it is being deleted; the rows would be orphans).
func deleteVpnBaselinesForInbound(inboundId int) {
	db := database.GetDB()
	if db == nil {
		return
	}
	if err := db.Where("inbound_id = ?", inboundId).
		Delete(&model.VpnInboundTrafficBaseline{}).Error; err != nil {
		logger.Warningf("vpn baselines: discard for inbound %d: %v", inboundId, err)
	}
}

// vpnBaselineUser is the minimal user projection the baseline math
// runs on.
type vpnBaselineUser struct {
	name   string
	stored string
	up     int64
	down   int64
}

// loadVpnBaselineUsers loads the user rows of one user table. For
// OpenVPN only the given surface scope's rows are returned.
func loadVpnBaselineUsers(userKind, scope string) ([]vpnBaselineUser, error) {
	db := database.GetDB()
	if db == nil {
		return nil, nil
	}
	var out []vpnBaselineUser
	switch userKind {
	case vpnBaselineUserOpenVPN:
		var rows []model.OpenVPNUser
		if err := db.Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.EffectiveScope() != scope {
				continue
			}
			out = append(out, vpnBaselineUser{name: r.Name, stored: r.InboundIds, up: r.Up, down: r.Down})
		}
	case vpnBaselineUserOpenConnect:
		var rows []model.OpenConnectUser
		if err := db.Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, vpnBaselineUser{name: r.Name, stored: r.InboundIds, up: r.Up, down: r.Down})
		}
	default:
		var rows []model.L2TPUser
		if err := db.Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, vpnBaselineUser{name: r.Name, stored: r.InboundIds, up: r.Up, down: r.Down})
		}
	}
	return out, nil
}

// vpnBaselineRegistry returns the registry rows entitlement resolution
// for a user table runs against (OpenVPN restricted to the surface
// scope, exactly like the stats projection).
func vpnBaselineRegistry(userKind, scope string) ([]model.VpnInbound, error) {
	svc := NewVpnInboundService()
	if userKind == vpnBaselineUserOpenVPN {
		return svc.ListInboundsScoped("", scope)
	}
	return svc.ListInbounds("")
}

// syncVpnUserBaselines reconciles one user's baselines after an
// entitlement change: inbounds the user GAINED are baselined at the
// user's current counters (their history must not appear on the new
// inbound's row), inbounds LOST have their baseline dropped. Called by
// the modules' entitlement setters after the new entitlement is
// persisted; best-effort by design.
func syncVpnUserBaselines(userKind, scope, userName, oldStored, newStored string, up, down int64) {
	db := database.GetDB()
	if db == nil {
		return
	}
	inbounds, err := vpnBaselineRegistry(userKind, scope)
	if err != nil {
		logger.Warningf("vpn baselines: registry for %s/%s: %v", userKind, userName, err)
		return
	}
	for _, kind := range vpnBaselineKinds(userKind) {
		oldEff := EntitledInboundIds(oldStored, kind, inbounds)
		newEff := EntitledInboundIds(newStored, kind, inbounds)
		for _, id := range newEff {
			if model.InboundIdsContain(oldEff, id) {
				continue
			}
			if err := upsertVpnBaseline(db, id, userKind, userName, up, down); err != nil {
				logger.Warningf("vpn baselines: gain %s/%s -> %d: %v", userKind, userName, id, err)
			}
		}
		for _, id := range oldEff {
			if model.InboundIdsContain(newEff, id) {
				continue
			}
			if err := deleteVpnBaseline(db, id, userKind, userName); err != nil {
				logger.Warningf("vpn baselines: loss %s/%s -> %d: %v", userKind, userName, id, err)
			}
		}
	}
}

// initVpnUserBaselines baselines a freshly created user's entitled
// inbounds at zero (their counters start at zero; the row must count
// everything they do from here on).
func initVpnUserBaselines(userKind, scope, userName, stored string) {
	db := database.GetDB()
	if db == nil {
		return
	}
	inbounds, err := vpnBaselineRegistry(userKind, scope)
	if err != nil {
		logger.Warningf("vpn baselines: registry for %s/%s: %v", userKind, userName, err)
		return
	}
	for _, kind := range vpnBaselineKinds(userKind) {
		for _, id := range EntitledInboundIds(stored, kind, inbounds) {
			if err := upsertVpnBaseline(db, id, userKind, userName, 0, 0); err != nil {
				logger.Warningf("vpn baselines: init %s/%s -> %d: %v", userKind, userName, id, err)
			}
		}
	}
}

// baselineNewInboundUsers runs right after an inbound is created:
// every user effectively entitled to it at this moment (for a new
// default that includes the fallback riders) is baselined at their
// current counters, so the fresh row starts at zero and counts only
// usage accrued on it.
func baselineNewInboundUsers(ib *model.VpnInbound) {
	if ib == nil {
		return
	}
	db := database.GetDB()
	if db == nil {
		return
	}
	userKind := vpnBaselineUserKind(ib.Kind)
	scope := ""
	if ib.Kind == model.VpnInboundKindOpenVPN {
		scope = ib.EffectiveScope()
	}
	inbounds, err := vpnBaselineRegistry(userKind, scope)
	if err != nil {
		logger.Warningf("vpn baselines: registry for inbound %d: %v", ib.Id, err)
		return
	}
	users, err := loadVpnBaselineUsers(userKind, scope)
	if err != nil {
		logger.Warningf("vpn baselines: users for inbound %d: %v", ib.Id, err)
		return
	}
	for _, u := range users {
		eff := EntitledInboundIds(u.stored, ib.Kind, inbounds)
		if !model.InboundIdsContain(eff, ib.Id) {
			continue
		}
		if err := upsertVpnBaseline(db, ib.Id, userKind, u.name, u.up, u.down); err != nil {
			logger.Warningf("vpn baselines: create %d/%s: %v", ib.Id, u.name, err)
		}
	}
}

// baselinePromotedUsers runs after a default delete-promotion: users
// whose effective entitlement now lands on the successor WITHOUT an
// explicit stored share (the fallback riders) are baselined on it at
// their current counters, so the promoted row does not inherit their
// history. Users already holding a baseline for the successor keep it
// (they were explicitly entitled before the promotion).
func baselinePromotedUsers(kind, scope string, successorId int) {
	db := database.GetDB()
	if db == nil || successorId <= 0 {
		return
	}
	userKind := vpnBaselineUserKind(kind)
	inbounds, err := vpnBaselineRegistry(userKind, scope)
	if err != nil {
		logger.Warningf("vpn baselines: registry for promotion to %d: %v", successorId, err)
		return
	}
	users, err := loadVpnBaselineUsers(userKind, scope)
	if err != nil {
		logger.Warningf("vpn baselines: users for promotion to %d: %v", successorId, err)
		return
	}
	var existing []model.VpnInboundTrafficBaseline
	if err := db.Where("inbound_id = ? AND user_kind = ?", successorId, userKind).
		Find(&existing).Error; err != nil {
		logger.Warningf("vpn baselines: load for promotion to %d: %v", successorId, err)
		return
	}
	have := make(map[string]bool, len(existing))
	for _, b := range existing {
		have[b.UserName] = true
	}
	for _, u := range users {
		if have[u.name] {
			continue
		}
		eff := EntitledInboundIds(u.stored, kind, inbounds)
		if !model.InboundIdsContain(eff, successorId) {
			continue
		}
		if err := upsertVpnBaseline(db, successorId, userKind, u.name, u.up, u.down); err != nil {
			logger.Warningf("vpn baselines: promote %d/%s: %v", successorId, u.name, err)
		}
	}
}

// vpnBaselineResolver computes per-(inbound, user) traffic deltas for
// the unified list projection. Baselines are loaded once per stats
// pass; a missing baseline is initialised to the user's current
// counters on the spot (self-healing: legacy rows and any maintenance
// hook that was missed start at zero instead of dumping the user's
// lifetime history onto the row), and a baseline ABOVE the current
// counters — only possible after a counter reset or a same-name user
// recreation — is re-based to current for the same reason. Corrected
// rows are persisted by flush.
type vpnBaselineResolver struct {
	db    *gorm.DB
	rows  map[vpnBaselineKey]model.VpnInboundTrafficBaseline
	dirty map[vpnBaselineKey]model.VpnInboundTrafficBaseline
	off   bool
}

func newVpnBaselineResolver(db *gorm.DB) *vpnBaselineResolver {
	r := &vpnBaselineResolver{
		db:    db,
		rows:  map[vpnBaselineKey]model.VpnInboundTrafficBaseline{},
		dirty: map[vpnBaselineKey]model.VpnInboundTrafficBaseline{},
	}
	if db == nil {
		r.off = true
		return r
	}
	var all []model.VpnInboundTrafficBaseline
	if err := db.Find(&all).Error; err != nil {
		// Table not migrated yet (or unreadable): fall back to the
		// raw counters rather than failing the whole list.
		r.off = true
		return r
	}
	for _, b := range all {
		r.rows[vpnBaselineKey{b.InboundId, b.UserKind, b.UserName}] = b
	}
	return r
}

// delta returns the usage accrued on the inbound since the user's
// baseline: max(0, current − baseline) per direction.
func (r *vpnBaselineResolver) delta(inboundId int, userKind, userName string, up, down int64) (int64, int64) {
	if r.off {
		return up, down
	}
	key := vpnBaselineKey{inboundId, userKind, userName}
	b, ok := r.rows[key]
	if !ok {
		nb := model.VpnInboundTrafficBaseline{
			InboundId: inboundId, UserKind: userKind, UserName: userName, Up: up, Down: down,
		}
		r.rows[key] = nb
		r.dirty[key] = nb
		return 0, 0
	}
	changed := false
	if up < b.Up {
		b.Up = up
		changed = true
	}
	if down < b.Down {
		b.Down = down
		changed = true
	}
	if changed {
		r.rows[key] = b
		r.dirty[key] = b
	}
	return up - b.Up, down - b.Down
}

// flush persists baselines the pass initialised or corrected.
// Best-effort: a failed write only means the next pass redoes it.
func (r *vpnBaselineResolver) flush() {
	if r.off || len(r.dirty) == 0 {
		return
	}
	for _, b := range r.dirty {
		row := b
		if err := upsertVpnBaseline(r.db, row.InboundId, row.UserKind, row.UserName, row.Up, row.Down); err != nil {
			logger.Warningf("vpn baselines: flush %d/%s/%s: %v", row.InboundId, row.UserKind, row.UserName, err)
		}
	}
	r.dirty = map[vpnBaselineKey]model.VpnInboundTrafficBaseline{}
}
