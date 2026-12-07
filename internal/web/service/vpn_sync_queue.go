package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"

	"gorm.io/gorm"
)

// Durable async daemon sync for VPN module inbounds.
//
// The inbound write endpoints used to run the daemon materialisation
// (systemctl start/stop, certificate issuance, ocserv/strongSwan
// re-renders) inline, before responding. On a host whose systemd/dbus
// is degraded each of those calls can burn its whole context budget,
// so a create/delete that had ALREADY committed its registry row hung
// for minutes and then reported failure — the UI never invalidated
// and the change "only appeared after a manual refresh".
//
// Now the endpoints commit the registry change, record a durable
// VpnSyncTask (see model.VpnSyncTask) and respond immediately. A
// background worker drains the queue: kicked on every enqueue, swept
// every 30 s, and drained once at startup, so a sync requested before
// a panel restart is still applied after it. A task is deleted only
// when its sync succeeds; failures stay queued with their attempt
// count and last error until the daemon side converges.

type vpnSyncPayload struct {
	Inbound    *model.VpnInbound `json:"inbound,omitempty"`
	WasDefault bool              `json:"wasDefault,omitempty"`
	// Install requests (VpnSyncActionInstall): the endpoint's
	// requested daemon port/proto for the explicit stack install.
	InstallPort  int    `json:"installPort,omitempty"`
	InstallProto string `json:"installProto,omitempty"`
	// Client-sync requests (VpnSyncActionClientSync): the OpenVPN
	// client whose daemon-side state must converge. Revoke marks the
	// delete path's deferred half: the worker revokes the client's
	// certificate (regenerating the CRL) before the CCD convergence.
	ClientName string `json:"clientName,omitempty"`
	Revoke     bool   `json:"revoke,omitempty"`
	// Kill marks a module client-sync (OpenConnect / IPsec) whose
	// worker pass must also terminate the client's live sessions
	// (the delete / disable paths' deferred half).
	Kill bool `json:"kill,omitempty"`
}

// EnqueueVpnInboundSync records a "materialise this inbound's current
// registry state" task and kicks the worker.
func EnqueueVpnInboundSync(ib *model.VpnInbound) error {
	if ib == nil {
		return errors.New("cannot enqueue a daemon sync for a nil inbound")
	}
	payload, err := json.Marshal(vpnSyncPayload{Inbound: ib})
	if err != nil {
		return err
	}
	return enqueueVpnSyncTask(ib.Kind, ib.Id, model.VpnSyncActionSync, string(payload))
}

// EnqueueVpnInboundRemove records a "tear this inbound's daemon down"
// task. The registry row is deleted before this is called, so the
// payload carries the row snapshot the teardown is driven from.
// wasDefault matters for OpenConnect, whose default inbound owns the
// shared main ocserv layout: deleting it syncs the promoted successor
// (or tears the shared daemon down when none remains) instead of
// removing a per-inbound runtime.
func EnqueueVpnInboundRemove(ib *model.VpnInbound, wasDefault bool) error {
	if ib == nil {
		return errors.New("cannot enqueue a daemon removal for a nil inbound")
	}
	payload, err := json.Marshal(vpnSyncPayload{Inbound: ib, WasDefault: wasDefault})
	if err != nil {
		return err
	}
	return enqueueVpnSyncTask(ib.Kind, ib.Id, model.VpnSyncActionRemove, string(payload))
}

// EnqueueVpnDaemonResync records a sync for the shared-stack kinds
// (IKEv2 / L2TP), whose daemon state is a global re-render of the
// whole registry rather than a per-inbound materialisation.
func EnqueueVpnDaemonResync(kind string, inboundId int) error {
	return enqueueVpnSyncTask(kind, inboundId, model.VpnSyncActionSync, "")
}

// EnqueueOpenVPNInstall records the explicit, admin-triggered OpenVPN
// stack installation as a durable queue task (inbound id 0 — the stack
// is global, not an inbound). Installation is the ONE provisioning
// operation that may install packages and build the CA, and it is
// only ever started from the OpenVPN page's install endpoint; running
// it through the queue keeps a minutes-long apt-get/PKI build out of
// the HTTP request while the durability contract (survives restarts,
// retried until it succeeds) still applies.
func EnqueueOpenVPNInstall(port int, proto string) error {
	payload, err := json.Marshal(vpnSyncPayload{InstallPort: port, InstallProto: proto})
	if err != nil {
		return err
	}
	return enqueueVpnSyncTask(model.VpnInboundKindOpenVPN, 0, model.VpnSyncActionInstall, string(payload))
}

// EnqueueOpenVPNClientSync records a client convergence task for one
// OpenVPN client (kind "openvpn", inbound id 0 — the convergence is
// scope-wide, not per-inbound). Client create/update paths commit
// their DB change and enqueue this instead of running SyncAllCCD
// inline: that sync polls every inbound's management socket (a dead
// daemon burns its full dial+read deadline per socket) and rewrites
// every CCD file, which on a sick host made saves hang past the HTTP
// write timeout and report failure for changes that had landed. The
// payload's client name is informational for a plain convergence —
// SyncAllCCD is idempotent and scope-wide, so one queued plain task
// covers any number of edits.
func EnqueueOpenVPNClientSync(name string) error {
	return enqueueOpenVPNClientSyncTask(vpnSyncPayload{ClientName: name})
}

// EnqueueOpenVPNClientRevoke records the delete path's deferred half:
// the worker kicks the client's sessions, revokes its certificate and
// regenerates the CRL, then converges CCD state. DeleteClient itself
// only removes the DB row and the on-disk cert material inline (the
// anti-resurrection guarantee); the privileged revoke script and the
// CRL regeneration are exactly the slow shell work that must not sit
// in the delete request.
func EnqueueOpenVPNClientRevoke(name string) error {
	return enqueueOpenVPNClientSyncTask(vpnSyncPayload{ClientName: name, Revoke: true})
}

// EnqueueModuleClientSync records a client convergence task for one
// OpenConnect or IPsec (IKEv2/L2TP) client — the fixed12 extension of
// the fixed10 treatment. Client create/update/delete paths for those
// kinds used to run ocpasswd / ipsec.secrets+chap-secrets sync /
// rereadsecrets inline; on a host with dead systemd/dbus each of
// those execs burned its whole deadline, so a create whose DB row had
// already landed reported failure (and OC creates rolled back
// entirely). Now the paths commit the row, enqueue this task and
// respond; the worker materialises the daemon-side state. kill marks
// the delete/disable paths: the worker also terminates the client's
// live sessions. IPsec client syncs are recorded under the L2TP kind
// (the two kinds share one user table and one secrets render).
func EnqueueModuleClientSync(kind, name string, kill bool) error {
	if kind == model.VpnInboundKindIKEv2 {
		kind = model.VpnInboundKindL2TP
	}
	return enqueueClientSyncTask(kind, vpnSyncPayload{ClientName: name, Kill: kill})
}

// enqueueOpenVPNClientSyncTask inserts a client-sync task with a
// payload-aware supersede. The generic (kind, inbound) supersede
// cannot be used here: client-sync shares its (openvpn, 0) slot with
// the install action, and within client-sync a pending revoke is real
// per-client work no later plain convergence re-creates. The rules:
//   - a plain convergence supersedes a queued plain convergence
//     (SyncAllCCD is idempotent; one pending copy is enough);
//   - a revoke supersedes only a queued revoke for the SAME client;
//   - nothing here ever touches install tasks or other clients'
//     revokes.
func enqueueOpenVPNClientSyncTask(payload vpnSyncPayload) error {
	return enqueueClientSyncTask(model.VpnInboundKindOpenVPN, payload)
}

// enqueueClientSyncTask is the shared payload-aware client-sync
// insert. Supersede discipline (per kind): a plain convergence
// supersedes queued plain convergences (the convergence is
// idempotent and reads current DB state, so one pending copy covers
// any number of edits); a per-client deferred task (an OpenVPN
// revoke, a module kill) supersedes only the same kind of task for
// the SAME client; nothing here touches install tasks, inbound
// syncs/removes, or other clients' deferred work.
func enqueueClientSyncTask(kind string, payload vpnSyncPayload) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var existing []model.VpnSyncTask
	if err := db.Where("kind = ? AND inbound_id = ? AND action = ?",
		kind, 0, model.VpnSyncActionClientSync).
		Find(&existing).Error; err != nil {
		return fmt.Errorf("load queued client syncs: %w", err)
	}
	perClient := payload.Revoke || payload.Kill
	for i := range existing {
		var queued vpnSyncPayload
		if existing[i].Payload != "" {
			_ = json.Unmarshal([]byte(existing[i].Payload), &queued)
		}
		queuedPerClient := queued.Revoke || queued.Kill
		superseded := false
		if perClient {
			superseded = queuedPerClient && queued.ClientName == payload.ClientName
		} else {
			superseded = !queuedPerClient
		}
		if superseded {
			if err := db.Where("id = ?", existing[i].Id).
				Delete(&model.VpnSyncTask{}).Error; err != nil {
				return fmt.Errorf("clear superseded client sync task: %w", err)
			}
		}
	}
	task := &model.VpnSyncTask{
		Kind:      kind,
		InboundId: 0,
		Action:    model.VpnSyncActionClientSync,
		Payload:   string(data),
	}
	if err := db.Create(task).Error; err != nil {
		return fmt.Errorf("record client sync task: %w", err)
	}
	KickVpnSync()
	return nil
}

func enqueueVpnSyncTask(kind string, inboundId int, action string, payload string) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	// One live task per (kind, inbound): the newest request supersedes
	// whatever is still queued for the same inbound. A sync reads the
	// CURRENT registry state when it runs, so dropping an older sync
	// loses nothing; dropping a stale remove matters when SQLite
	// recycled the deleted row's id for a new inbound — the new
	// inbound's sync must never be followed by the old row's teardown.
	//
	// Inbound id 0 is the global slot, shared by heterogeneous actions
	// (the OpenVPN stack install, client syncs): there the supersede
	// is restricted to the SAME action, because dropping another
	// action's task would lose work no later task re-creates (a
	// queued install, a pending client revoke).
	deleteQuery := db.Where("kind = ? AND inbound_id = ?", kind, inboundId)
	if inboundId == 0 {
		deleteQuery = deleteQuery.Where("action = ?", action)
	}
	if err := deleteQuery.Delete(&model.VpnSyncTask{}).Error; err != nil {
		return fmt.Errorf("clear superseded vpn sync tasks: %w", err)
	}
	task := &model.VpnSyncTask{Kind: kind, InboundId: inboundId, Action: action, Payload: payload}
	if err := db.Create(task).Error; err != nil {
		return fmt.Errorf("record vpn sync task: %w", err)
	}
	KickVpnSync()
	return nil
}

var (
	vpnSyncKickCh      = make(chan struct{}, 1)
	vpnSyncWorkerOnce  sync.Once
	vpnSyncDrainActive atomic.Bool
)

// KickVpnSync wakes the drain worker without blocking the caller.
func KickVpnSync() {
	select {
	case vpnSyncKickCh <- struct{}{}:
	default:
	}
}

// StartVpnSyncWorker starts the queue's drain loop exactly once: an
// immediate drain (tasks recorded before a restart are applied, not
// forgotten), then a drain on every kick and on a 30 s sweep (the
// retry path for tasks whose sync failed while the host's systemd was
// degraded).
func StartVpnSyncWorker() {
	vpnSyncWorkerOnce.Do(func() {
		go func() {
			DrainVpnSyncQueue()
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-vpnSyncKickCh:
					DrainVpnSyncQueue()
				case <-ticker.C:
					DrainVpnSyncQueue()
				}
			}
		}()
	})
}

// DrainVpnSyncQueue applies every queued task in request order. A
// task whose sync succeeds is deleted; a failing task stays queued
// (attempts + last error recorded) for the next drain. Concurrent
// drains are coalesced: a second caller returns immediately and the
// running drain picks up anything enqueued before it finishes (and
// the periodic sweep covers the rest).
func DrainVpnSyncQueue() {
	if !vpnSyncDrainActive.CompareAndSwap(false, true) {
		return
	}
	defer vpnSyncDrainActive.Store(false)

	db := database.GetDB()
	if db == nil {
		return
	}
	// Bound the daemon logs (F1): at most once an hour, truncate any
	// OpenVPN daemon log that grew past the cap. Cheap (one atomic
	// load) on drains that are not due.
	maybeCapOpenVPNLogs()
	var tasks []model.VpnSyncTask
	if err := db.Order("id asc").Limit(200).Find(&tasks).Error; err != nil {
		logger.Errorf("vpn sync queue: load tasks: %v", err)
		return
	}
	for i := range tasks {
		task := tasks[i]
		if err := executeVpnSyncTask(&task); err != nil {
			logger.Errorf("vpn sync queue: %s %s inbound %d failed (attempt %d): %v",
				task.Kind, task.Action, task.InboundId, task.Attempts+1, err)
			_ = db.Model(&model.VpnSyncTask{}).Where("id = ?", task.Id).
				Updates(map[string]any{
					"attempts":   task.Attempts + 1,
					"last_error": err.Error(),
				}).Error
			continue
		}
		_ = db.Where("id = ?", task.Id).Delete(&model.VpnSyncTask{}).Error
	}
}

// executeVpnSyncTask is the drain's dispatch, a variable so tests can
// substitute a recorder and exercise the queue mechanics (durability,
// supersede, retry) without real daemons.
var executeVpnSyncTask = defaultExecuteVpnSyncTask

func defaultExecuteVpnSyncTask(task *model.VpnSyncTask) error {
	var payload vpnSyncPayload
	if task.Payload != "" {
		if err := json.Unmarshal([]byte(task.Payload), &payload); err != nil {
			return fmt.Errorf("decode sync payload: %w", err)
		}
	}
	switch task.Kind {
	case model.VpnInboundKindOpenVPN:
		svc := NewOpenVPNService()
		if task.Action == model.VpnSyncActionClientSync {
			// Client convergence is scope-wide (InboundId 0 has no
			// registry row to load): run it before any per-inbound
			// dispatch.
			return executeOpenVPNClientSyncTask(svc, payload)
		}
		if task.Action == model.VpnSyncActionInstall {
			// The explicit stack installation: the only task that
			// installs packages / builds the shared CA. Started by
			// the install endpoint, executed here so the request
			// never waits on it.
			return svc.AutoInstallOpenVPN(payload.InstallPort, payload.InstallProto)
		}
		if task.Action == model.VpnSyncActionRemove {
			if payload.Inbound == nil {
				return errors.New("remove task carries no inbound snapshot")
			}
			return svc.RemoveOpenVPNInbound(payload.Inbound)
		}
		ib, err := loadVpnSyncInbound(task.InboundId)
		if err != nil {
			return err
		}
		if ib == nil {
			// The row vanished after the sync was queued (deleted
			// again): nothing to materialise. A remove task for the
			// deletion, when one exists, performs the teardown.
			return nil
		}
		return svc.SyncOpenVPNInbound(ib)
	case model.VpnInboundKindOpenConnect:
		svc := NewOpenConnectService()
		if task.Action == model.VpnSyncActionClientSync {
			return executeOpenConnectClientSyncTask(svc, payload)
		}
		if task.Action == model.VpnSyncActionRemove {
			if payload.Inbound == nil {
				return errors.New("remove task carries no inbound snapshot")
			}
			if payload.WasDefault {
				// The default's runtime is a role — the shared main
				// ocserv layout — which the promoted successor has
				// assumed; sync it. With no successor the kind is
				// gone: stop the shared daemon.
				successor, err := NewVpnInboundService().DefaultInbound(model.VpnInboundKindOpenConnect)
				if err == nil && successor != nil {
					return svc.SyncOpenConnectInbound(successor)
				}
				if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
				return svc.TeardownOpenConnectDefault()
			}
			return svc.RemoveOpenConnectInbound(payload.Inbound)
		}
		ib, err := loadVpnSyncInbound(task.InboundId)
		if err != nil {
			return err
		}
		if ib == nil {
			return nil
		}
		return svc.SyncOpenConnectInbound(ib)
	case model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP:
		if task.Action == model.VpnSyncActionClientSync {
			return executeIPSecClientSyncTask(payload)
		}
		// One shared strongSwan stack: every registry change is the
		// same global re-render, for syncs and removals alike.
		return NewL2TPService().ResyncDaemon()
	}
	return fmt.Errorf("unknown vpn sync kind %q", task.Kind)
}

// executeOpenVPNClientSyncTask runs one queued client convergence.
// A revoke payload first performs the delete path's deferred
// privileged work — kick any live session (best-effort: the CRL is
// the authoritative lockout), revoke the certificate and regenerate
// the CRL — then the CCD convergence recomputes every client's block
// state from the DB (disabled / expired / over-quota / admin-limit /
// combined block) and kicks blocked clients that are still online.
// EnforceDeviceLimits closes the pass so a LimitIP lowered by an edit
// is applied to live sessions with the same immediacy the old inline
// UpdateClient had; the periodic OpenVPN job runs the same pairing.
func executeOpenVPNClientSyncTask(svc *OpenVPNService, payload vpnSyncPayload) error {
	if payload.Revoke && payload.ClientName != "" {
		_ = svc.KillClient(payload.ClientName)
		svc.revokeClientCert(payload.ClientName)
	}
	if err := svc.SyncAllCCD(); err != nil {
		return err
	}
	svc.EnforceDeviceLimits()
	return nil
}

// executeOpenConnectClientSyncTask converges one OC client's
// daemon-side state from the DB: a live row gets its ocpasswd entry,
// lock state and per-user config on its entitled inbounds (stale
// entries elsewhere removed); a vanished row gets its entries removed
// everywhere. A kill payload (delete / disable) also terminates the
// client's live sessions — after the entitlement pass, so a disabled
// user is locked in ocpasswd before the kill lands.
func executeOpenConnectClientSyncTask(svc *OpenConnectService, payload vpnSyncPayload) error {
	name := payload.ClientName
	if name == "" {
		return errors.New("openconnect client-sync task carries no client name")
	}
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.OpenConnectUser
	err := db.Where("name = ?", name).First(&user).Error
	switch {
	case err == nil:
		if syncErr := svc.syncClientEntitlement(&user); syncErr != nil {
			return syncErr
		}
	case errors.Is(err, gorm.ErrRecordNotFound):
		for _, rt := range svc.allOcRuntimes() {
			_ = svc.ocpasswdDeleteFor(rt, name)
			svc.ocpasswdForgetLockFor(rt, name)
			_ = os.Remove(filepath.Join(rt.PerUserDir, name))
		}
	default:
		return err
	}
	if payload.Kill {
		_ = svc.KillClient(name)
	}
	return nil
}

// executeIPSecClientSyncTask converges the shared IPsec secrets from
// the DB (SyncSecrets re-renders chap-secrets + ipsec.secrets from
// current rows and reloads strongSwan). A kill payload (delete /
// disable) also terminates the client's live PPP sessions.
func executeIPSecClientSyncTask(payload vpnSyncPayload) error {
	svc := NewL2TPService()
	if err := svc.SyncSecrets(); err != nil {
		return err
	}
	if payload.Kill && payload.ClientName != "" {
		_ = svc.KillClient(payload.ClientName)
	}
	return nil
}

// loadVpnSyncInbound loads the registry row a sync task refers to; a
// missing row is (nil, nil) — the task is complete, not failed.
func loadVpnSyncInbound(id int) (*model.VpnInbound, error) {
	ib, err := NewVpnInboundService().GetInbound(id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return ib, nil
}
