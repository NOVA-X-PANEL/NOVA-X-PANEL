package model

// OpenVPNUser represents an OpenVPN client account with traffic accounting,
// expiration time, and concurrent IP limit enforcement.
type OpenVPNUser struct {
	Id            int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Name          string `json:"name" gorm:"uniqueIndex;not null"`
	Password      string `json:"password" gorm:"default:''"`
	Enable        bool   `json:"enable" gorm:"default:true"`
	TotalGB       int64  `json:"totalGB" gorm:"default:0"`                                 // 0 means unlimited; >0 limit in GB
	ExpiryTime    int64  `json:"expiryTime" gorm:"default:0"`                              // 0 means unlimited; >0 timestamp in ms
	LimitIP       int    `json:"limitIp" gorm:"default:0"`                                 // 0 means unlimited; >0 max concurrent IPs
	Up            int64  `json:"up" gorm:"default:0"`                                      // cumulative bytes uploaded
	Down          int64  `json:"down" gorm:"default:0"`                                    // cumulative bytes downloaded
	CombinedBlock bool   `json:"combinedBlock" gorm:"column:combined_block;default:false"` // set by the shared-quota job when the cross-module total for this SubId is exhausted/expired
	OwnerAdminId  int    `json:"ownerAdminId" gorm:"column:owner_admin_id;default:0;index"`
	SubId         string `json:"subId" gorm:"column:sub_id;default:'';index"`
	Email         string `json:"email" gorm:"column:email;default:'';index"`
	// InboundIds is a JSON list of VpnInbound ids (kind=openvpn) this
	// account is entitled to. Empty means "default inbound only" — the
	// entitlement every pre-multi-inbound row had.
	InboundIds string `json:"inboundIds" gorm:"column:inbound_ids;type:text;default:''"`
	// StaticIp optionally pins the client's tunnel address (written to the
	// per-inbound client-config-dir). Must sit in the reserved top quarter
	// of the inbound subnet. Empty = dynamic pool address.
	StaticIp  string `json:"staticIp" gorm:"column:static_ip;default:''"`
	CreatedAt int64  `json:"createdAt" gorm:"autoCreateTime"`
	UpdatedAt int64  `json:"updatedAt" gorm:"autoUpdateTime"`
}
