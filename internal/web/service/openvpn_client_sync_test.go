package service

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// fixed10 regression tests: OpenVPN client saves must not converge
// daemon state inline. The convergence (SyncAllCCD's management-socket
// polling, session kills, the privileged revoke + CRL regeneration)
// moves to the durable client-sync queue, so a save on a host with a
// dead daemon answers immediately and the worker converges later —
// the Turkey failure behind this round was an edit-with-attach whose
// inline polls burned past the HTTP write timeout, so the UI reported
// failure for a change that had already landed.

// startBlackHoleListener returns a TCP address that accepts
// connections and never answers: a management socket whose daemon is
// wedged. Every poll of it costs the full read deadline (3 s).
func startBlackHoleListener(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return ln.Addr().String()
}

func clientSyncTasks(t *testing.T) []model.VpnSyncTask {
	t.Helper()
	var tasks []model.VpnSyncTask
	if err := database.GetDB().
		Where("action = ?", model.VpnSyncActionClientSync).
		Order("id asc").Find(&tasks).Error; err != nil {
		t.Fatalf("load client-sync tasks: %v", err)
	}
	return tasks
}

func decodeClientSyncPayload(t *testing.T, task model.VpnSyncTask) vpnSyncPayload {
	t.Helper()
	var p vpnSyncPayload
	if task.Payload != "" {
		if err := json.Unmarshal([]byte(task.Payload), &p); err != nil {
			t.Fatalf("decode client-sync payload %q: %v", task.Payload, err)
		}
	}
	return p
}

// TestUpdateClientEntitlementBlackHoleConvergesViaQueue is the
// headline regression: with the (legacy) daemon's management socket
// black-holed, an entitlement save must return immediately — the old
// code ended the save with an inline SyncAllCCD whose poll of the
// dead socket alone cost ~3 s — and must leave a client-sync task the
// worker then executes (its SyncAllCCD clears a stale CCD entry).
func TestUpdateClientEntitlementBlackHoleConvergesViaQueue(t *testing.T) {
	root := t.TempDir()
	overrideOpenVPNTree(t, root)

	oldMgmt := mgmtAddressOverride
	mgmtAddressOverride = startBlackHoleListener(t)
	t.Cleanup(func() { mgmtAddressOverride = oldMgmt })

	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	// The DB bootstrap seeds a default inbound-scope "server" inbound;
	// fetch it when present, create it otherwise.
	var ib model.VpnInbound
	if err := db.Where("kind = ? AND name = ?", model.VpnInboundKindOpenVPN, "server").
		Order("id asc").First(&ib).Error; err != nil {
		ib = model.VpnInbound{
			Kind: model.VpnInboundKindOpenVPN, Name: "server",
			Scope: model.VpnScopeInbound, Enable: true, IsDefault: true,
			Port: 1194, Proto: "udp", Subnet: "10.8.0.0/24",
		}
		if err := db.Create(&ib).Error; err != nil {
			t.Fatalf("create inbound: %v", err)
		}
	}
	user := &model.OpenVPNUser{
		Name: "bhuser", Password: "pw", Enable: true,
		Scope: model.VpnScopeInbound,
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	// A stale CCD "disable" entry for the (enabled) user: only a real
	// SyncAllCCD pass removes it, which is how the test proves the
	// worker executed the convergence, not just the enqueue.
	ccdPath := filepath.Join(getCcdDir(), "bhuser")
	if err := os.MkdirAll(getCcdDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ccdPath, []byte("disable\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewOpenVPNService()
	start := time.Now()
	err := svc.UpdateClientEntitlement("bhuser", model.FormatInboundIds([]int{ib.Id}), "", true, false)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("UpdateClientEntitlement: %v", err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("entitlement save took %v with a black-holed management socket; "+
			"the daemon convergence must be queued, not inline (one dead-socket poll costs ~3 s)", elapsed)
	}

	tasks := clientSyncTasks(t)
	if len(tasks) != 1 {
		t.Fatalf("client-sync tasks = %d, want exactly 1 queued convergence", len(tasks))
	}
	task := tasks[0]
	if task.Kind != model.VpnInboundKindOpenVPN || task.InboundId != 0 {
		t.Fatalf("client-sync task keyed wrong: %+v", task)
	}
	if p := decodeClientSyncPayload(t, task); p.ClientName != "bhuser" || p.Revoke {
		t.Fatalf("client-sync payload = %+v, want a plain convergence for bhuser", p)
	}

	// The worker executes it: the task drains and the CCD state
	// converges (the stale disable entry is gone).
	DrainVpnSyncQueue()
	if n := countSyncTasks(t); n != 0 {
		t.Fatalf("client-sync task must drain on success; %d tasks remain", n)
	}
	if _, err := os.Stat(ccdPath); !os.IsNotExist(err) {
		t.Fatalf("stale CCD disable entry survived the queued convergence (stat err = %v)", err)
	}
}

// TestDeleteClientDefersRevokeToQueue: DeleteClient removes the DB
// row and the cert material inline (the anti-resurrection guarantee)
// but must NOT run the privileged revoke inline — the queued
// client-sync task performs it, and only then does the certificate
// land on the published CRL.
func TestDeleteClientDefersRevokeToQueue(t *testing.T) {
	root := t.TempDir()
	easyRsaDir, serverDir := overrideOpenVPNTree(t, root)
	buildOpenSSLStylePKI(t, easyRsaDir)
	if err := os.MkdirAll(serverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	svc := NewOpenVPNService()

	// Scaffold the CA database the way production converges (an
	// inbound sync's ensureOpenVPNCRL), so easy-rsa issuance records
	// the cert in the index and the revoke has something to mark.
	if err := svc.regenerateOpenVPNCRL(context.Background()); err != nil {
		t.Fatalf("initial gen-crl: %v", err)
	}
	if err := svc.AddClient("del1", "pw", 0, 0, 0); err != nil {
		t.Fatalf("AddClient: %v", err)
	}
	crtPath := filepath.Join(easyRsaDir, "pki", "issued", "del1.crt")
	crtPEM, err := os.ReadFile(crtPath)
	if err != nil {
		t.Fatalf("read issued cert: %v", err)
	}
	block, _ := pem.Decode(crtPEM)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse issued cert: %v", err)
	}
	serial := cert.SerialNumber

	// Whatever setup queued is not part of the assertion.
	if err := db.Where("id > 0").Delete(&model.VpnSyncTask{}).Error; err != nil {
		t.Fatalf("clear setup tasks: %v", err)
	}

	if err := svc.DeleteClient("del1"); err != nil {
		t.Fatalf("DeleteClient: %v", err)
	}

	// Inline guarantees: the row and the cert material are gone NOW.
	var rows int64
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "del1").Count(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("user row survived DeleteClient (%d rows)", rows)
	}
	if _, err := os.Stat(crtPath); !os.IsNotExist(err) {
		t.Fatalf("issued cert survived DeleteClient (stat err = %v)", err)
	}

	// The revoke has NOT run yet: the index entry is still valid and
	// the published CRL does not list the certificate.
	if idx := readIndex(t, easyRsaDir); !indexEntryValid(idx, "del1") {
		t.Fatalf("index entry for del1 must still be valid before the queued revoke runs:\n%s", idx)
	}
	if crlHasSerial(t, serial) {
		t.Fatal("certificate reached the CRL before the queued revoke ran — the revoke must be deferred")
	}

	// Exactly one queued task, carrying the revoke marker.
	tasks := clientSyncTasks(t)
	if len(tasks) != 1 {
		t.Fatalf("client-sync tasks = %d, want exactly 1 queued revoke", len(tasks))
	}
	if p := decodeClientSyncPayload(t, tasks[0]); p.ClientName != "del1" || !p.Revoke {
		t.Fatalf("queued payload = %+v, want a revoke for del1", p)
	}

	// The worker performs the revoke: the index entry flips to R and
	// the regenerated CRL lists the certificate.
	DrainVpnSyncQueue()
	if n := countSyncTasks(t); n != 0 {
		t.Fatalf("revoke task must drain on success; %d tasks remain", n)
	}
	if idx := readIndex(t, easyRsaDir); !indexEntryRevoked(idx, "del1") {
		t.Fatalf("index entry for del1 must be revoked after the queued revoke:\n%s", idx)
	}
	if !crlHasSerial(t, serial) {
		t.Fatal("certificate is not on the published CRL after the queued revoke")
	}
	// And the cert material stays gone (no resurrection vector).
	if _, err := os.Stat(crtPath); !os.IsNotExist(err) {
		t.Fatalf("issued cert reappeared after the queued revoke (stat err = %v)", err)
	}
}

// TestClientSyncSupersedeRules pins the queue's coalescing contract:
// plain convergences collapse into one, revokes are per-client and
// survive unrelated convergences, and neither side can supersede a
// queued stack install (the other tenant of the (openvpn, 0) slot).
func TestClientSyncSupersedeRules(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	totalTasks := func() int64 {
		var n int64
		if err := db.Model(&model.VpnSyncTask{}).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}

	must(EnqueueOpenVPNClientSync("a"))
	must(EnqueueOpenVPNClientSync("a"))
	if tasks := clientSyncTasks(t); len(tasks) != 1 {
		t.Fatalf("two plain convergences must coalesce into one task, got %d", len(tasks))
	}

	must(EnqueueOpenVPNClientRevoke("a"))
	if tasks := clientSyncTasks(t); len(tasks) != 2 {
		t.Fatalf("a revoke must queue alongside the plain convergence, got %d tasks", len(tasks))
	}

	must(EnqueueOpenVPNClientSync("b"))
	tasks := clientSyncTasks(t)
	if len(tasks) != 2 {
		t.Fatalf("a new plain convergence replaces only the old plain one, got %d tasks", len(tasks))
	}
	plain := 0
	for _, task := range tasks {
		if p := decodeClientSyncPayload(t, task); !p.Revoke {
			plain++
			if p.ClientName != "b" {
				t.Fatalf("surviving plain convergence is for %q, want b", p.ClientName)
			}
		}
	}
	if plain != 1 {
		t.Fatalf("plain convergences = %d, want 1", plain)
	}

	must(EnqueueOpenVPNClientRevoke("b"))
	must(EnqueueOpenVPNClientRevoke("a")) // supersedes revoke-a only
	if tasks := clientSyncTasks(t); len(tasks) != 3 {
		t.Fatalf("per-client revokes must coexist, got %d tasks", len(tasks))
	}

	must(EnqueueOpenVPNInstall(1194, "udp"))
	if n := totalTasks(); n != 4 {
		t.Fatalf("install must queue alongside client syncs, total = %d", n)
	}
	must(EnqueueOpenVPNClientSync("c"))
	if n := totalTasks(); n != 4 {
		t.Fatalf("a client sync must never supersede a queued install, total = %d", n)
	}
	var installs []model.VpnSyncTask
	if err := db.Where("action = ?", model.VpnSyncActionInstall).Find(&installs).Error; err != nil {
		t.Fatal(err)
	}
	if len(installs) != 1 {
		t.Fatalf("install tasks = %d, want the queued install intact", len(installs))
	}
}

func readIndex(t *testing.T, easyRsaDir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(easyRsaDir, "pki", "index.txt"))
	if err != nil {
		t.Fatalf("read index.txt: %v", err)
	}
	return string(data)
}

func indexEntryValid(index, name string) bool {
	return indexEntryHasStatus(index, name, "V")
}

func indexEntryRevoked(index, name string) bool {
	return indexEntryHasStatus(index, name, "R")
}

func indexEntryHasStatus(index, name, status string) bool {
	for _, line := range strings.Split(index, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == status && fields[len(fields)-1] == "/CN="+name {
			return true
		}
	}
	return false
}

func crlHasSerial(t *testing.T, serial *big.Int) bool {
	t.Helper()
	data, err := os.ReadFile(openVPNCrlPath)
	if err != nil {
		t.Fatalf("read published CRL: %v", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatal("published CRL is not PEM")
	}
	crl, err := x509.ParseRevocationList(block.Bytes)
	if err != nil {
		t.Fatalf("parse published CRL: %v", err)
	}
	for _, entry := range crl.RevokedCertificateEntries {
		if entry.SerialNumber.String() == serial.String() {
			return true
		}
	}
	return false
}
