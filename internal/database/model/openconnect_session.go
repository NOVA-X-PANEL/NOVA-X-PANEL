package model

// OpenConnectSession tracks one live ocserv session (as reported by
// `occtl --json show users`) so the accounting job can fold per-session
// counter deltas into OpenConnectUser.Up/Down without double-counting across
// panel restarts. When a session disappears from occtl output the row is
// marked Ended and kept until ocserv's disconnect-script spool record for
// that user arrives with the session's final STATS_BYTES_IN/OUT totals; the
// job then adds only the not-yet-counted remainder and deletes the row.
// Ended rows older than the finalization window are dropped by the job
// (their post-last-poll tail is lost, the same loss window the OpenVPN
// module accepts when its daemon restarts).
type OpenConnectSession struct {
	Id          int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Name        string `json:"name" gorm:"not null;index"`
	SessionId   string `json:"sessionId" gorm:"column:session_id;default:'';index"`
	RealIp      string `json:"realIp" gorm:"column:real_ip;default:''"`
	VirtualIp   string `json:"virtualIp" gorm:"column:virtual_ip;default:''"`
	LastRx      int64  `json:"lastRx" gorm:"column:last_rx;default:0"` // last counted bytes client -> server (user upload)
	LastTx      int64  `json:"lastTx" gorm:"column:last_tx;default:0"` // last counted bytes server -> client (user download)
	ConnectedAt int64  `json:"connectedAt" gorm:"column:connected_at;default:0"`
	Ended       bool   `json:"ended" gorm:"default:false;index"`
	EndedAt     int64  `json:"endedAt" gorm:"column:ended_at;default:0"`
	UpdatedAt   int64  `json:"updatedAt" gorm:"column:updated_at;default:0"`
}

// VPNFinalReceipt bridges a committed accounting transaction and spool unlink.
type VPNFinalReceipt struct {
	Digest string `gorm:"primaryKey"`
}
