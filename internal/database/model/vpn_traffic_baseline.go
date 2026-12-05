package model

// VpnInboundTrafficBaseline is the per-(inbound, user) traffic baseline
// behind the unified Inbounds page's VPN row counters. Module traffic
// accounting is per USER (one cumulative up/down pair on the user row),
// never per inbound — so a row's "traffic" is defined as the usage a
// user accrued WHILE entitled to that inbound: current counters minus
// the counters captured when the entitlement began (inbound created,
// user attached, user created, default promoted onto the user).
//
// Baselines are display-only state for the unified list projection:
// quota, combined-block and every other consumer keep reading the raw
// user counters exactly as before.
type VpnInboundTrafficBaseline struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	InboundId int    `json:"inboundId" gorm:"uniqueIndex:idx_vpn_traffic_baseline,priority:1;not null;index"`
	// UserKind names the user TABLE the account lives in, not the
	// inbound kind: "openvpn" (OpenVPNUser), "openconnect"
	// (OpenConnectUser) or "l2tp" (L2TPUser — one row backs both the
	// ikev2 and l2tp inbounds, told apart by InboundId).
	UserKind  string `json:"userKind" gorm:"uniqueIndex:idx_vpn_traffic_baseline,priority:2;size:16;not null"`
	UserName  string `json:"userName" gorm:"uniqueIndex:idx_vpn_traffic_baseline,priority:3;not null"`
	Up        int64  `json:"up" gorm:"default:0"`
	Down      int64  `json:"down" gorm:"default:0"`
	CreatedAt int64  `json:"createdAt" gorm:"autoCreateTime"`
	UpdatedAt int64  `json:"updatedAt" gorm:"autoUpdateTime"`
}
