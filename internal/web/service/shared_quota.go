package service

import (
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// Shared quota: one subscription identity (SubId) can own a row in every VPN
// module (Xray clients, OpenVPN, OpenConnect, L2TP). Each module enforces
// its own per-row limit, but the purchased plan is a single number — this
// service is the ledger that sums usage across all rows of one identity and,
// when the combined total reaches the combined limit (or the earliest
// expiry passes), blocks the user in EVERY module via each row's
// CombinedBlock flag (honoured by each module's own enforcement path) and
// kills live sessions.
//
// Semantics (documented product decision, mirroring OVIRA_STUDY §3):
//   - combined used  = Σ(up+down) over the identity's Xray client traffic
//     and every module row;
//   - combined limit = the largest positive limit configured on any of the
//     identity's rows (provisioning writes the same plan value everywhere;
//     max() keeps an unlimited (0) row from silently erasing a real limit);
//   - combined expiry = the earliest positive expiry across the rows;
//   - enforcement is poll-based (this job's cadence), so a fast user can
//     overshoot by up to one cycle of traffic — the same approximation the
//     OpenVPN module already accepts.
//
// Xray-side blocking is intentionally NOT done here: Xray clients keep their
// own per-client enforcement in the core. This job blocks the three daemon
// modules, which previously had no cross-module view at all.

// ModuleUsageRow is one module row's contribution to an identity total.
type ModuleUsageRow struct {
	Up         int64
	Down       int64
	TotalGB    int64 // per-row limit in GB (0 = unlimited)
	ExpiryTime int64 // ms epoch (0 = unlimited)
}

// IdentitySummary is the combined view of one subscription identity.
type IdentitySummary struct {
	Used     int64 // bytes, all modules + Xray
	Limit    int64 // bytes, 0 = unlimited
	Expiry   int64 // ms epoch, 0 = unlimited
	Breached bool
}

// SummarizeIdentity is the pure core of the shared-quota computation.
// xrayUsed/xrayLimit/xrayExpiry carry the Xray side (limit and expiry in
// bytes / ms as stored on the client records). Unit tested.
func SummarizeIdentity(rows []ModuleUsageRow, xrayUsed, xrayLimit, xrayExpiry int64, nowMs int64) IdentitySummary {
	sum := IdentitySummary{Used: xrayUsed, Limit: xrayLimit, Expiry: xrayExpiry}
	for _, r := range rows {
		sum.Used += r.Up + r.Down
		if lim := r.TotalGB * 1024 * 1024 * 1024; lim > sum.Limit {
			sum.Limit = lim
		}
		if r.ExpiryTime > 0 && (sum.Expiry == 0 || r.ExpiryTime < sum.Expiry) {
			sum.Expiry = r.ExpiryTime
		}
	}
	if sum.Limit > 0 && sum.Used >= sum.Limit {
		sum.Breached = true
	}
	if sum.Expiry > 0 && nowMs >= sum.Expiry {
		sum.Breached = true
	}
	return sum
}

// SharedQuotaService enforces combined limits across the VPN modules.
type SharedQuotaService struct{}

func NewSharedQuotaService() *SharedQuotaService {
	return &SharedQuotaService{}
}

// xrayIdentityTotals sums Xray client traffic for one SubId via its client
// records, returning used bytes, the largest record limit (bytes) and the
// earliest record expiry (ms).
func xrayIdentityTotals(subId string) (used, limit, expiry int64) {
	db := database.GetDB()
	if db == nil {
		return 0, 0, 0
	}
	var records []model.ClientRecord
	if err := db.Where("sub_id = ?", subId).Find(&records).Error; err != nil || len(records) == 0 {
		return 0, 0, 0
	}
	emails := make([]string, 0, len(records))
	for _, r := range records {
		if r.Email != "" {
			emails = append(emails, r.Email)
		}
		if r.TotalGB > limit {
			limit = r.TotalGB
		}
		if r.ExpiryTime > 0 && (expiry == 0 || r.ExpiryTime < expiry) {
			expiry = r.ExpiryTime
		}
	}
	if len(emails) == 0 {
		return 0, limit, expiry
	}
	var traffics []xray.ClientTraffic
	if err := db.Where("email IN ?", emails).Find(&traffics).Error; err == nil {
		for _, t := range traffics {
			used += t.Up + t.Down
		}
	}
	return used, limit, expiry
}

// EnforceCombinedQuotas runs one shared-quota cycle over every identity
// that has at least one module row. Called by the shared-quota job.
func (s *SharedQuotaService) EnforceCombinedQuotas() {
	db := database.GetDB()
	if db == nil {
		return
	}

	subIds := map[string]bool{}
	var ovpnUsers []model.OpenVPNUser
	var ocUsers []model.OpenConnectUser
	var l2tpUsers []model.L2TPUser
	_ = db.Find(&ovpnUsers).Error
	_ = db.Find(&ocUsers).Error
	_ = db.Find(&l2tpUsers).Error
	// Combined quotas are a unified-surface feature: only INBOUND-scope
	// OpenVPN rows take part. Module-scope users keep their individual
	// per-module limits (enforced by the OpenVPN traffic job) and are
	// never combined-blocked from here.
	filtered := ovpnUsers[:0]
	for _, u := range ovpnUsers {
		if u.EffectiveScope() == model.VpnScopeInbound {
			filtered = append(filtered, u)
		}
	}
	ovpnUsers = filtered
	for _, u := range ovpnUsers {
		if u.SubId != "" {
			subIds[u.SubId] = true
		}
	}
	for _, u := range ocUsers {
		if u.SubId != "" {
			subIds[u.SubId] = true
		}
	}
	for _, u := range l2tpUsers {
		if u.SubId != "" {
			subIds[u.SubId] = true
		}
	}
	if len(subIds) == 0 {
		return
	}

	ovpnSvc := NewOpenVPNService()
	ocSvc := NewOpenConnectService()
	l2tpSvc := NewL2TPService()
	nowMs := time.Now().UnixMilli()

	for subId := range subIds {
		var rows []ModuleUsageRow
		var myOvpn []model.OpenVPNUser
		var myOC []model.OpenConnectUser
		var myL2TP []model.L2TPUser
		for _, u := range ovpnUsers {
			if u.SubId == subId {
				myOvpn = append(myOvpn, u)
				rows = append(rows, ModuleUsageRow{Up: u.Up, Down: u.Down, TotalGB: u.TotalGB, ExpiryTime: u.ExpiryTime})
			}
		}
		for _, u := range ocUsers {
			if u.SubId == subId {
				myOC = append(myOC, u)
				rows = append(rows, ModuleUsageRow{Up: u.Up, Down: u.Down, TotalGB: u.TotalGB, ExpiryTime: u.ExpiryTime})
			}
		}
		for _, u := range l2tpUsers {
			if u.SubId == subId {
				myL2TP = append(myL2TP, u)
				rows = append(rows, ModuleUsageRow{Up: u.Up, Down: u.Down, TotalGB: u.TotalGB, ExpiryTime: u.ExpiryTime})
			}
		}

		xUsed, xLimit, xExpiry := xrayIdentityTotals(subId)
		summary := SummarizeIdentity(rows, xUsed, xLimit, xExpiry, nowMs)

		for _, u := range myOvpn {
			if u.CombinedBlock != summary.Breached {
				_ = db.Model(&model.OpenVPNUser{}).Where("id = ?", u.Id).
					Update("combined_block", summary.Breached).Error
				if summary.Breached {
					_ = ovpnSvc.KillClient(u.Name)
				}
			}
		}
		for _, u := range myOC {
			if u.CombinedBlock != summary.Breached {
				_ = db.Model(&model.OpenConnectUser{}).Where("id = ?", u.Id).
					Update("combined_block", summary.Breached).Error
				if summary.Breached {
					_ = ocSvc.KillClient(u.Name)
				}
			}
		}
		for _, u := range myL2TP {
			if u.CombinedBlock != summary.Breached {
				_ = db.Model(&model.L2TPUser{}).Where("id = ?", u.Id).
					Update("combined_block", summary.Breached).Error
				if summary.Breached {
					_ = l2tpSvc.KillClient(u.Name)
				}
			}
		}
	}
}
