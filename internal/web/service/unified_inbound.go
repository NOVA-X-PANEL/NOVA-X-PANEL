package service

import (
	"sort"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// UnifiedInboundEntry is one row of the merged inbound list behind the
// Inbounds page: Ovira's "one list, every entry has a kind" model. Xray
// inbounds and the standalone VPN modules' registry rows (vpn_inbounds)
// are projected into the same shape so the page renders a single table.
//
// The projection is a pure read model over the existing services — the
// Xray side comes from InboundService (scope-filtered, with client
// counts from ClientStats) and the VPN side from VpnInboundService.
// Nothing is duplicated or persisted.
//
// Settings is deliberately NOT projected for VPN rows: the registry
// settings JSON carries module secrets (L2TP PSK, OpenConnect camouflage
// secret). The edit flow re-reads the row through the module's own
// owner-gated /inbounds endpoint instead.
type UnifiedInboundEntry struct {
	Family string `json:"family"` // "xray" | "vpn"
	Kind   string `json:"kind"`   // "xray" | openvpn | openconnect | ikev2 | l2tp
	Id     int    `json:"id"`
	Remark string `json:"remark"`
	Port   int    `json:"port"`
	Enable bool   `json:"enable"`

	// Xray rows only.
	Protocol string `json:"protocol,omitempty"`

	// ClientCount is the number of clients attached to the row: Xray
	// client-stat rows for Xray inbounds, entitled module users for
	// VPN inbounds (see vpnRowStats for the entitlement semantics).
	ClientCount int `json:"clientCount"`

	// Up/Down are the row's traffic in bytes. They are populated for
	// VPN rows only in this projection (the page takes Xray traffic
	// from the live Xray pipeline): per entitled user, the usage
	// accrued WHILE entitled to this inbound — the user's cumulative
	// counters minus their per-inbound baseline (see vpnRowStats).
	// A user entitled to two inbounds of one kind contributes the
	// usage accrued since each entitlement began to both rows —
	// module accounting is per user, never split per inbound.
	Up   int64 `json:"up,omitempty"`
	Down int64 `json:"down,omitempty"`

	// VPN rows only.
	Name       string `json:"name,omitempty"`
	Proto      string `json:"proto,omitempty"`
	Subnet     string `json:"subnet,omitempty"`
	RemoteHost string `json:"remoteHost,omitempty"`
	RemotePort int    `json:"remotePort,omitempty"`
	IsDefault  bool   `json:"isDefault,omitempty"`
	// AuthMode is the OpenVPN sign-in mode ("userpass" | "cert" |
	// "certpass") parsed from the registry row's settings; openvpn
	// rows only. The client form uses it to decide whether to collect
	// explicit OpenVPN credentials.
	AuthMode string `json:"authMode,omitempty"`
}

// UnifiedInboundService merges the Xray inbound list with the VPN module
// registry for the unified Inbounds page.
type UnifiedInboundService struct {
	inboundService *InboundService
	vpnService     *VpnInboundService
}

func NewUnifiedInboundService() *UnifiedInboundService {
	return &UnifiedInboundService{
		inboundService: &InboundService{},
		vpnService:     NewVpnInboundService(),
	}
}

// ListUnifiedInbounds returns the merged list: Xray inbounds visible to
// the given access scope plus the VPN registry rows of every kind the
// caller may read, ordered globally by id — main's invariant for the
// Inbounds page's single table. The per-kind kind/default/id ordering
// inside ListInboundsScoped is untouched (per-kind pages and
// entitlement rely on it).
// vpnKindVisible gates each VPN kind; a nil map means "no VPN rows"
// (e.g. a scoped admin without any module read grant).
func (s *UnifiedInboundService) ListUnifiedInbounds(scope InboundAccessScope, vpnKindVisible map[string]bool) ([]UnifiedInboundEntry, error) {
	out := []UnifiedInboundEntry{}

	xrayInbounds, err := s.inboundService.GetInboundsForScope(scope)
	if err != nil {
		return nil, err
	}
	for _, ib := range xrayInbounds {
		if ib == nil {
			continue
		}
		out = append(out, UnifiedInboundEntry{
			Family:      "xray",
			Kind:        "xray",
			Id:          ib.Id,
			Remark:      ib.Remark,
			Port:        ib.Port,
			Enable:      ib.Enable,
			Protocol:    string(ib.Protocol),
			ClientCount: len(ib.ClientStats),
		})
	}

	if len(vpnKindVisible) > 0 {
		// The unified list shows the INBOUND scope's OpenVPN rows; the
		// legacy module section's inbounds never appear here (other
		// kinds are not scoped and pass through untouched).
		rows, err := s.vpnService.ListInboundsScoped("", model.VpnScopeInbound)
		if err != nil {
			return nil, err
		}
		stats, err := s.vpnRowStats(rows)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if !vpnKindVisible[row.Kind] {
				continue
			}
			// IPsec rows show the EFFECTIVE subnet (row-wins, then the
			// l2tp_subnet module setting / resolved IKEv2 pool): the
			// stored Subnet is usually empty, which rendered as "-"
			// while the status API reported the real pool (F4).
			subnet := EffectiveVpnInboundSubnet(&row)
			entry := UnifiedInboundEntry{
				Family:     "vpn",
				Kind:       row.Kind,
				Id:         row.Id,
				Remark:     row.Remark,
				Port:       row.Port,
				Enable:     row.Enable,
				Name:       row.Name,
				Proto:      row.Proto,
				Subnet:     subnet,
				RemoteHost: row.RemoteHost,
				RemotePort: row.RemotePort,
				IsDefault:  row.IsDefault,
			}
			if st, ok := stats[row.Id]; ok {
				entry.ClientCount = st.count
				entry.Up = st.up
				entry.Down = st.down
			}
			if row.Kind == model.VpnInboundKindOpenVPN {
				rowCopy := row
				entry.AuthMode = ParseOvpnInboundSettings(&rowCopy).AuthMode
			}
			out = append(out, entry)
		}
	}

	// The merged list is the page's single table: restore main's
	// invariant and order it globally by id. The per-kind
	// kind/default/id ordering inside ListInboundsScoped is untouched
	// (per-kind pages and entitlement rely on it).
	sort.SliceStable(out, func(i, j int) bool { return out[i].Id < out[j].Id })

	return out, nil
}

// vpnRowTraffic accumulates one VPN registry row's client count and
// its baseline-relative traffic.
type vpnRowTraffic struct {
	count int
	up    int64
	down  int64
}

// vpnRowStats aggregates, per VPN registry row, how many module users
// are entitled to it and how much traffic those users have consumed
// WHILE entitled to it.
//
// Entitlement resolution is EntitledInboundIds — the modules' own
// semantics: a stored list naming nothing of the kind (including the
// empty pre-multi-inbound list) resolves to the kind's default
// inbound. L2TPUser rows back both IPsec kinds from one credential
// set, so they are resolved once per kind. Counting is per user per
// inbound: a user entitled to two inbounds of a kind counts toward
// both. The traffic itself is baseline-relative (see
// vpn_traffic_baseline.go): each user contributes max(0, counters −
// baseline) — the usage accrued since their entitlement to that
// inbound began — so a freshly created inbound reads zero even when
// its (fallback) users carry a long lifetime history, and inbounds
// predating the baseline table self-heal to zero on first sight.
func (s *UnifiedInboundService) vpnRowStats(rows []model.VpnInbound) (map[int]vpnRowTraffic, error) {
	byKind := map[string][]model.VpnInbound{}
	for _, row := range rows {
		byKind[row.Kind] = append(byKind[row.Kind], row)
	}
	stats := map[int]vpnRowTraffic{}
	db := database.GetDB()
	resolver := newVpnBaselineResolver(db)
	add := func(userKind, name, stored string, up, down int64, kinds ...string) {
		for _, kind := range kinds {
			inbounds := byKind[kind]
			if len(inbounds) == 0 {
				continue
			}
			for _, id := range EntitledInboundIds(stored, kind, inbounds) {
				dUp, dDown := resolver.delta(id, userKind, name, up, down)
				st := stats[id]
				st.count++
				st.up += dUp
				st.down += dDown
				stats[id] = st
			}
		}
	}

	if len(byKind[model.VpnInboundKindOpenVPN]) > 0 {
		var users []model.OpenVPNUser
		if err := db.Find(&users).Error; err != nil {
			return nil, err
		}
		for _, u := range users {
			// Only inbound-scope users count toward the unified rows;
			// module-scope users belong to the legacy module section.
			if u.EffectiveScope() != model.VpnScopeInbound {
				continue
			}
			add(vpnBaselineUserOpenVPN, u.Name, u.InboundIds, u.Up, u.Down, model.VpnInboundKindOpenVPN)
		}
	}
	if len(byKind[model.VpnInboundKindOpenConnect]) > 0 {
		var users []model.OpenConnectUser
		if err := db.Find(&users).Error; err != nil {
			return nil, err
		}
		for _, u := range users {
			add(vpnBaselineUserOpenConnect, u.Name, u.InboundIds, u.Up, u.Down, model.VpnInboundKindOpenConnect)
		}
	}
	if len(byKind[model.VpnInboundKindIKEv2]) > 0 || len(byKind[model.VpnInboundKindL2TP]) > 0 {
		var users []model.L2TPUser
		if err := db.Find(&users).Error; err != nil {
			return nil, err
		}
		for _, u := range users {
			add(vpnBaselineUserIPsec, u.Name, u.InboundIds, u.Up, u.Down, model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP)
		}
	}
	resolver.flush()
	return stats, nil
}
