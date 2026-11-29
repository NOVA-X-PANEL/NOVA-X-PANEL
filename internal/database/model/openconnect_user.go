package model

// OpenConnectUser represents a Cisco AnyConnect / OpenConnect (ocserv) client
// account. It mirrors OpenVPNUser field-for-field so the subscription layer
// and the shared-quota job can treat every VPN module uniformly: one identity
// (SubId) owns one row per module, each row carrying its own cumulative
// Up/Down counters that the aggregator sums.
//
// The plaintext Password is kept in the panel DB (exactly like OpenVPNUser)
// because the subscription page must present the credentials to the account
// owner; the system password file (/etc/ocserv/ocpasswd) only ever stores
// ocpasswd-generated crypt(3) hashes — the panel drives the ocpasswd tool and
// never writes a hash (or a plaintext password) into that file itself.
type OpenConnectUser struct {
	Id            int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Name          string `json:"name" gorm:"uniqueIndex;not null"`
	Password      string `json:"password" gorm:"default:''"`
	Enable        bool   `json:"enable" gorm:"default:true"`
	TotalGB       int64  `json:"totalGB" gorm:"default:0"`                                 // 0 means unlimited; >0 limit in GB
	ExpiryTime    int64  `json:"expiryTime" gorm:"default:0"`                              // 0 means unlimited; >0 timestamp in ms
	LimitIP       int    `json:"limitIp" gorm:"default:0"`                                 // 0 means unlimited; >0 max concurrent sessions (config-per-user max-same-clients)
	Up            int64  `json:"up" gorm:"default:0"`                                      // cumulative bytes uploaded (client -> server)
	Down          int64  `json:"down" gorm:"default:0"`                                    // cumulative bytes downloaded (server -> client)
	CombinedBlock bool   `json:"combinedBlock" gorm:"column:combined_block;default:false"` // set by the shared-quota job when the cross-module total for this SubId is exhausted/expired
	OwnerAdminId  int    `json:"ownerAdminId" gorm:"column:owner_admin_id;default:0;index"`
	SubId         string `json:"subId" gorm:"column:sub_id;default:'';index"`
	Email         string `json:"email" gorm:"column:email;default:'';index"`
	// InboundIds is a JSON list of VpnInbound ids (kind=openconnect) this
	// account is entitled to. Empty means "default inbound only".
	InboundIds string `json:"inboundIds" gorm:"column:inbound_ids;type:text;default:''"`
	// SpeedLimit optionally caps this user's throughput in kbit/s, written
	// to ocserv's config-per-user (rx/tx-data-rate). 0 = unlimited.
	SpeedLimit int   `json:"speedLimit" gorm:"column:speed_limit;default:0"`
	CreatedAt  int64 `json:"createdAt" gorm:"autoCreateTime"`
	UpdatedAt  int64 `json:"updatedAt" gorm:"autoUpdateTime"`
}
