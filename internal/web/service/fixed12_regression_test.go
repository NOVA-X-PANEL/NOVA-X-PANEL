package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// fixed12 regression tests.
//
// Class A: every client-facing address must resolve through the shared
// chain (attached Host override -> entitled/default inbound remoteHost
// -> module remote host -> detected server IP). The legacy generators
// below skipped the inbound remoteHost step, so on a host whose
// inbounds carry remoteHost=85.9.106.174 while the server IP differs,
// they advertised the raw server IP.
//
// Class B: OpenConnect / IPsec client CRUD must commit the DB row and
// enqueue a durable client-sync instead of running ocpasswd /
// rereadsecrets inline, so a wedged privileged exec (dead dbus) can
// never fail a save whose row already landed.

const fixed12RemoteHost = "85.9.106.174"

func seedFixed12L2TPInbound(t *testing.T) {
	t.Helper()
	_, l2tp := seedMigratedIPSecPanel(t)
	if err := database.GetDB().Model(&model.VpnInbound{}).
		Where("id = ?", l2tp.Id).
		Update("remote_host", fixed12RemoteHost).Error; err != nil {
		t.Fatalf("set l2tp remote_host: %v", err)
	}
	if err := moduleSettingSet("l2tp_psk", "fixed12-psk"); err != nil {
		t.Fatalf("set psk: %v", err)
	}
}

// (a) L2TP subscription endpoint + mobileconfig must honour the L2TP
// inbound's remoteHost. The subscription /info legacy blocks (L2TP
// server AND the IKEv2 legacy server/remoteId) are both rendered from
// L2TPSubEndpoint, so this also pins (b).
func TestFixed12L2TPSubEndpointHonoursInboundRemoteHost(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	seedFixed12L2TPInbound(t)

	host, _ := L2TPSubEndpoint()
	if host != fixed12RemoteHost {
		t.Fatalf("L2TPSubEndpoint host = %q, want inbound remoteHost %q", host, fixed12RemoteHost)
	}

	user := &model.L2TPUser{Name: "f12user", Password: "pw-f12-1"}
	conf, err := NewL2TPService().GenerateMobileConfig(user)
	if err != nil {
		t.Fatalf("GenerateMobileConfig: %v", err)
	}
	if !strings.Contains(conf, fixed12RemoteHost) {
		t.Fatalf("l2tp.mobileconfig does not carry inbound remoteHost %q:\n%s", fixed12RemoteHost, conf)
	}
}

// (a2) OpenConnect legacy subscription endpoint must honour the
// default inbound's remoteHost (ConnectHostPort already did).
func TestFixed12OpenConnectSubEndpointHonoursInboundRemoteHost(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	// Migrations already seed the default OpenConnect inbound; point
	// its remoteHost at the tunnel endpoint.
	if err := database.GetDB().Model(&model.VpnInbound{}).
		Where("kind = ? AND is_default = ?", model.VpnInboundKindOpenConnect, true).
		Update("remote_host", fixed12RemoteHost).Error; err != nil {
		t.Fatalf("set oc remote_host: %v", err)
	}
	host, _, _ := OpenConnectSubEndpoint()
	if host != fixed12RemoteHost {
		t.Fatalf("OpenConnectSubEndpoint host = %q, want inbound remoteHost %q", host, fixed12RemoteHost)
	}
}

func installHangingStub(t *testing.T, name string) {
	t.Helper()
	binDir := t.TempDir()
	stub := filepath.Join(binDir, name)
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nsleep 60\n"), 0755); err != nil {
		t.Fatalf("write %s stub: %v", name, err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// (c) OC client create must succeed fast even when ocpasswd hangs
// forever: the DB row commits and convergence is queued.
func TestFixed12OpenConnectAddClientSurvivesHangingOcpasswd(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	installHangingStub(t, "ocpasswd")
	isolateOcLockCache(t)

	start := time.Now()
	err := NewOpenConnectService().AddClient("f12ocuser", "pw-f12-oc", 0, 0, 0)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("AddClient with hanging ocpasswd: %v (after %s)", err, elapsed)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("AddClient took %s; client CRUD must not wait on privileged exec", elapsed)
	}
	var count int64
	database.GetDB().Model(&model.OpenConnectUser{}).Where("name = ?", "f12ocuser").Count(&count)
	if count != 1 {
		t.Fatalf("OC user row count = %d, want 1", count)
	}
	tasks := clientSyncTasks(t)
	found := false
	for _, task := range tasks {
		if task.Kind == model.VpnInboundKindOpenConnect {
			p := decodeClientSyncPayload(t, task)
			if p.ClientName == "f12ocuser" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("no queued openconnect client-sync task for f12ocuser; tasks=%v", tasks)
	}
}

// (d) IPsec client create must succeed fast even when rereadsecrets
// hangs forever: previously SyncSecrets ran inline, the create
// reported failure, yet the row had already landed.
func TestFixed12L2TPAddClientSurvivesHangingReload(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	seedMigratedIPSecPanel(t)
	redirectL2TPSecretPaths(t)
	installHangingStub(t, "ipsec")

	start := time.Now()
	err := NewL2TPService().AddClient("f12l2tpuser", "pw-f12-l2", 0, 0, 0)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("AddClient with hanging rereadsecrets: %v (after %s)", err, elapsed)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("AddClient took %s; client CRUD must not wait on rereadsecrets", elapsed)
	}
	var count int64
	database.GetDB().Model(&model.L2TPUser{}).Where("name = ?", "f12l2tpuser").Count(&count)
	if count != 1 {
		t.Fatalf("L2TP user row count = %d, want 1", count)
	}
	tasks := clientSyncTasks(t)
	found := false
	for _, task := range tasks {
		if task.Kind == model.VpnInboundKindL2TP || task.Kind == model.VpnInboundKindIKEv2 {
			p := decodeClientSyncPayload(t, task)
			if p.ClientName == "f12l2tpuser" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("no queued ipsec client-sync task for f12l2tpuser; tasks=%v", tasks)
	}
}
