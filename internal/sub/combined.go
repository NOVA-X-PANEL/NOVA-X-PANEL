package sub

import (
	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// Combined (multi-protocol) subscription identity: one SubId can own an
// Xray client set plus one row in each standalone VPN module (OpenVPN,
// OpenConnect, L2TP). This file resolves those rows and folds their usage
// into the traffic aggregates the subscription outputs report, so the
// Subscription-Userinfo header and the info page show ONE combined total —
// the same number the shared-quota job enforces (see
// internal/web/service/shared_quota.go).
//
// Combination rules (the one-plan model): module rows replicate the same
// purchased plan, so the combined limit is the largest positive limit among
// the identity's rows and the Xray aggregate, never a sum of module limits
// (that would multiply the plan by the number of modules). The combined
// expiry is the earliest positive expiry. Identities without module rows
// are completely unaffected.

// moduleIdentity holds the (optional) module rows of one subscription.
type moduleIdentity struct {
	ovpn *model.OpenVPNUser
	oc   *model.OpenConnectUser
	l2tp *model.L2TPUser
}

// resolveModuleIdentity finds the module rows for a subscription identity.
// Matching mirrors the lookup the sub server has always used for OpenVPN:
// sub_id = subId, or the row's name/email equals the subId or one of the
// identity's Xray client emails.
func resolveModuleIdentity(subId string, emails []string) moduleIdentity {
	var id moduleIdentity
	db := database.GetDB()
	if db == nil || subId == "" {
		return id
	}

	// OpenVPN folds into a subscription identity only from the INBOUND
	// scope: a module-scope user is the legacy module section's own
	// customer and never appears on a subscription page/info payload.
	var ovpnRows []model.OpenVPNUser
	if err := moduleIdentityQuery(db, subId, emails).Find(&ovpnRows).Error; err == nil {
		for i := range ovpnRows {
			if ovpnRows[i].EffectiveScope() == model.VpnScopeInbound {
				id.ovpn = &ovpnRows[i]
				break
			}
		}
	}
	var oc model.OpenConnectUser
	if err := moduleIdentityQuery(db, subId, emails).First(&oc).Error; err == nil && oc.Id > 0 {
		id.oc = &oc
	}
	var l2tp model.L2TPUser
	if err := moduleIdentityQuery(db, subId, emails).First(&l2tp).Error; err == nil && l2tp.Id > 0 {
		id.l2tp = &l2tp
	}
	return id
}

// moduleIdentityQuery builds the identity match for one module table:
// sub_id = subId, or name/email equal to the subId or one of the identity's
// Xray client emails.
func moduleIdentityQuery(db *gorm.DB, subId string, emails []string) *gorm.DB {
	q := db.Where("sub_id = ?", subId).Or("name = ?", subId).Or("email = ?", subId)
	if len(emails) > 0 {
		q = q.Or("email IN ?", emails).Or("name IN ?", emails)
	}
	return q
}

// usage sums the identity's module usage and derives the combined module
// limit (bytes, max positive) and expiry (ms, earliest positive).
func (id moduleIdentity) usage() (up, down, limitBytes, expiryMs int64) {
	rows := []struct {
		up, down, totalGB, expiry int64
		present                   bool
	}{
		{present: id.ovpn != nil},
		{present: id.oc != nil},
		{present: id.l2tp != nil},
	}
	if id.ovpn != nil {
		rows[0].up, rows[0].down, rows[0].totalGB, rows[0].expiry = id.ovpn.Up, id.ovpn.Down, id.ovpn.TotalGB, id.ovpn.ExpiryTime
	}
	if id.oc != nil {
		rows[1].up, rows[1].down, rows[1].totalGB, rows[1].expiry = id.oc.Up, id.oc.Down, id.oc.TotalGB, id.oc.ExpiryTime
	}
	if id.l2tp != nil {
		rows[2].up, rows[2].down, rows[2].totalGB, rows[2].expiry = id.l2tp.Up, id.l2tp.Down, id.l2tp.TotalGB, id.l2tp.ExpiryTime
	}
	for _, r := range rows {
		if !r.present {
			continue
		}
		up += r.up
		down += r.down
		if lim := r.totalGB * 1024 * 1024 * 1024; lim > limitBytes {
			limitBytes = lim
		}
		if r.expiry > 0 && (expiryMs == 0 || r.expiry < expiryMs) {
			expiryMs = r.expiry
		}
	}
	return up, down, limitBytes, expiryMs
}

// any reports whether the identity owns at least one module row.
func (id moduleIdentity) any() bool {
	return id.ovpn != nil || id.oc != nil || id.l2tp != nil
}

// anyEnabled reports whether at least one of the identity's module rows
// is enabled. Together with the Xray traffic record it decides the
// folded headline status of a subscription (fixed13 Class C): a
// VPN-only identity attached to no Xray inbound has no client_traffics
// row at all, so the traffic record alone would report it Inactive
// while its module service is live.
func (id moduleIdentity) anyEnabled() bool {
	return (id.ovpn != nil && id.ovpn.Enable) ||
		(id.oc != nil && id.oc.Enable) ||
		(id.l2tp != nil && id.l2tp.Enable)
}

// foldModuleUsage adds the identity's module usage into an Xray traffic
// aggregate and reconciles total/expiry to the combined plan values.
func (s *SubService) foldModuleUsage(subId string, emails []string, traffic xray.ClientTraffic) xray.ClientTraffic {
	id := resolveModuleIdentity(subId, emails)
	if !id.any() {
		return traffic
	}
	up, down, limitBytes, expiryMs := id.usage()
	traffic.Up += up
	traffic.Down += down
	if limitBytes > traffic.Total {
		traffic.Total = limitBytes
	}
	if expiryMs > 0 && (traffic.ExpiryTime == 0 || expiryMs < traffic.ExpiryTime) {
		traffic.ExpiryTime = expiryMs
	}
	return traffic
}
