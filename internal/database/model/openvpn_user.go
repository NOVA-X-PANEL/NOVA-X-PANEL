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
	QuotaDisabled bool   `json:"-" gorm:"column:quota_disabled;default:false"`             // set only when the admin-quota sweep disabled this user; reset re-activates only marked users
	// CertOnly marks certificate-only authentication: the client
	// certificate is the sole credential and no username/password is
	// collected, stored or rendered into profiles. It is written ONLY
	// explicitly at create/edit time (the admin supplied no OpenVPN
	// credentials); it is never inferred from an empty Password at
	// auth or render time. Default false keeps every pre-existing row
	// in username+password mode.
	CertOnly     bool `json:"certOnly" gorm:"column:cert_only;default:false"`
	OwnerAdminId int  `json:"ownerAdminId" gorm:"column:owner_admin_id;default:0;index"`
	// Scope is the owning panel surface: VpnScopeModule for users created
	// and managed by the legacy OpenVPN module section, VpnScopeInbound
	// for users owned by the unified Inbounds/Clients surfaces. The two
	// surfaces never read, count or mutate each other's users.
	Scope string `json:"scope" gorm:"default:'';index"`
	SubId string `json:"subId" gorm:"column:sub_id;default:'';index"`
	Email string `json:"email" gorm:"column:email;default:'';index"`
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

// EffectiveScope resolves the user's owning surface ("" — a row written
// before the split — belongs to the inbound side, matching the scope
// migration's backfill).
func (u *OpenVPNUser) EffectiveScope() string {
	return EffectiveVpnScope(u.Scope)
}
