package model

// VpnSyncTask is one durable pending daemon-sync request for a VPN
// module inbound. The inbound write endpoints (OpenVPN / OpenConnect /
// L2TP-IPsec add, update, delete, clone) commit their registry change
// first and record the daemon materialisation here instead of running
// it inline: on hosts whose systemd/dbus is degraded a single sync can
// block for minutes, which used to hang the request (and report
// failure) even though the registry write had already landed.
//
// The row IS the reliability contract: it survives panel restarts, a
// background worker drains the queue (kicked on enqueue, plus a
// periodic sweep and a drain at startup), and a task is only removed
// once its sync has actually succeeded — a failed sync stays queued
// with its attempt count and last error until the daemon side
// converges.
type VpnSyncTask struct {
	Id        int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Kind      string `json:"kind" gorm:"size:16;not null;index"` // a VpnInboundKind (openvpn | openconnect | ikev2 | l2tp)
	InboundId int    `json:"inboundId" gorm:"not null;index"`
	// Action: "sync" (materialise the row's current registry state) or
	// "remove" (tear the daemon down; Payload carries the deleted
	// row's snapshot because the registry row is already gone).
	Action    string `json:"action" gorm:"size:16;not null"`
	Payload   string `json:"payload" gorm:"type:text;default:''"`
	Attempts  int    `json:"attempts" gorm:"default:0"`
	LastError string `json:"lastError" gorm:"type:text;default:''"`
	CreatedAt int64  `json:"createdAt" gorm:"autoCreateTime"`
	UpdatedAt int64  `json:"updatedAt" gorm:"autoUpdateTime"`
}

// VpnSyncAction values for VpnSyncTask.Action.
const (
	VpnSyncActionSync   = "sync"
	VpnSyncActionRemove = "remove"
	// VpnSyncActionInstall is the explicit, admin-triggered OpenVPN
	// stack installation (Kind "openvpn", InboundId 0, Payload carries
	// the requested port/proto). It rides the same durable queue so
	// the one long-running provisioning operation never blocks an HTTP
	// request: the install endpoint enqueues and responds, the worker
	// runs the installer, and a panel restart mid-install resumes it.
	VpnSyncActionInstall = "install"
	// VpnSyncActionClientSync is an OpenVPN client convergence
	// (Kind "openvpn", InboundId 0, Payload names the client and may
	// carry a revoke marker). Client create/update/delete commit
	// their DB state and enqueue this instead of converging daemon
	// state inline: the convergence (CCD sync, session kills, cert
	// revocation + CRL regeneration) polls every inbound's
	// management socket and runs privileged shell work, which on a
	// host with dead daemons or a degraded systemd burned the whole
	// HTTP write timeout and made landed saves look failed. The
	// worker runs it where slowness is harmless.
	VpnSyncActionClientSync = "client-sync"
)
