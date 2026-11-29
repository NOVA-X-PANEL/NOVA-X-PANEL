package model

// L2TPUser represents an L2TP/IPsec (and IKEv2-EAP, same credentials) client
// account. It mirrors OpenVPNUser field-for-field so the subscription layer
// and the shared-quota job can treat every VPN module uniformly.
//
// Two L2TP-specific facts shape this model:
//   - The IPsec pre-shared key is NOT per-user; it is a per-module setting
//     (Ovira scopes it per-inbound). The per-user secret here is only the PPP
//     (chap-secrets) / EAP password, which pppd requires in clear text — the
//     same trade-off OpenVPNUser.Password already makes for sub-page display.
//   - Accounting is approximate by construction (PPP interface counters +
//     ip-down hook finals); see internal/web/service/l2tp.go.
type L2TPUser struct {
	Id            int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Name          string `json:"name" gorm:"uniqueIndex;not null"`
	Password      string `json:"password" gorm:"default:''"`
	Enable        bool   `json:"enable" gorm:"default:true"`
	TotalGB       int64  `json:"totalGB" gorm:"default:0"`                                 // 0 means unlimited; >0 limit in GB
	ExpiryTime    int64  `json:"expiryTime" gorm:"default:0"`                              // 0 means unlimited; >0 timestamp in ms
	LimitIP       int    `json:"limitIp" gorm:"default:0"`                                 // 0 means unlimited; >0 max concurrent PPP sessions (enforced by the job)
	Up            int64  `json:"up" gorm:"default:0"`                                      // cumulative bytes uploaded (client -> server)
	Down          int64  `json:"down" gorm:"default:0"`                                    // cumulative bytes downloaded (server -> client)
	CombinedBlock bool   `json:"combinedBlock" gorm:"column:combined_block;default:false"` // set by the shared-quota job
	OwnerAdminId  int    `json:"ownerAdminId" gorm:"column:owner_admin_id;default:0;index"`
	SubId         string `json:"subId" gorm:"column:sub_id;default:'';index"`
	Email         string `json:"email" gorm:"column:email;default:'';index"`
	// InboundIds is a JSON list of VpnInbound ids (kinds ikev2 and l2tp)
	// this account is entitled to. Empty means "the default IKEv2 inbound
	// plus the single L2TP inbound" — the entitlement every
	// pre-multi-inbound row had (one shared credential set for the stack).
	InboundIds string `json:"inboundIds" gorm:"column:inbound_ids;type:text;default:''"`
	CreatedAt  int64  `json:"createdAt" gorm:"autoCreateTime"`
	UpdatedAt  int64  `json:"updatedAt" gorm:"autoUpdateTime"`
}
