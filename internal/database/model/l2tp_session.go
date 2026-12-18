package model

// L2TPSession tracks one live PPP session of the L2TP module. pppd's ip-up
// hook writes a session-start record (interface <-> authenticated username)
// into the panel's spool directory; the accounting job turns those records
// plus live /sys/class/net/<iface> counters into rows here so deltas survive
// panel restarts. When the ip-down hook's final record arrives, the job adds
// the uncounted remainder and deletes the row.
type L2TPSession struct {
	Id          int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Name        string `json:"name" gorm:"not null;index"`
	Interface   string `json:"interface" gorm:"column:interface;not null;index"` // pppN device name
	RemoteIp    string `json:"remoteIp" gorm:"column:remote_ip;default:''"`      // PPP peer (tunnel) address
	LastRx      int64  `json:"lastRx" gorm:"column:last_rx;default:0"`           // last counted iface rx_bytes (user upload)
	LastTx      int64  `json:"lastTx" gorm:"column:last_tx;default:0"`           // last counted iface tx_bytes (user download)
	ChildMeter  bool   `json:"-" gorm:"not null;default:false"`                  // IKEv2 uses per-CHILD high-water marks
	ConnectedAt int64  `json:"connectedAt" gorm:"column:connected_at;default:0"` // from the ip-up record (unix seconds)
	Ended       bool   `json:"ended" gorm:"default:false;index"`
	EndedAt     int64  `json:"endedAt" gorm:"column:ended_at;default:0"`
	UpdatedAt   int64  `json:"updatedAt" gorm:"column:updated_at;default:0"`
}

// IKEv2ChildCounter is the durable high-water mark shared by periodic
// strongSwan samples and final CHILD_SA events. CHILD rekeys are distinct
// from IKE_SA lifetimes; a child's SPI pair survives IKE reparenting.
type IKEv2ChildCounter struct {
	Key       string `gorm:"primaryKey;size:64"`
	Name      string `gorm:"not null"`
	Rx        int64
	Tx        int64
	UpdatedAt int64 `gorm:"index;autoUpdateTime:milli"`
}
