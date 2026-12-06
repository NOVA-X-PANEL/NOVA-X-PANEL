package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
)

// stubIPsecRecording installs a fake `ipsec` binary on PATH that appends
// its argv (one line per invocation) to logPath and exits 0, except for
// invocations whose first argument is listed in failOn, which exit 1.
// Same PATH-stub pattern as TestL2TPSyncSecretsReloadFailureSurfaces.
func stubIPsecRecording(t *testing.T, failOn ...string) string {
	t.Helper()
	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "ipsec-calls.log")
	failCases := ""
	for _, arg := range failOn {
		failCases += arg + ") exit 1 ;;\n"
	}
	script := "#!/bin/sh\n" +
		"echo \"$@\" >> \"" + logPath + "\"\n" +
		"case \"$1\" in\n" + failCases + "esac\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "ipsec"), []byte(script), 0755); err != nil {
		t.Fatalf("write ipsec stub: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

// TestL2TPSyncSecretsReloadsConnections is the fixed13 class C-4 proof:
// an IPSec sync must (a) still reread secrets as before AND (b) issue the
// stroke conn reload, in that order — rereadsecrets alone never loads
// conns, which is how charon ran for days with zero conns loaded on a
// host whose daemon restarts fail.
func TestL2TPSyncSecretsReloadsConnections(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	seedMigratedIPSecPanel(t)
	seedL2TPUser(t, "c4-user", "pw-c4-1", nil)

	logPath := stubIPsecRecording(t)
	redirectL2TPSecretPaths(t)

	if err := NewL2TPService().SyncSecrets(); err != nil {
		t.Fatalf("SyncSecrets: %v", err)
	}
	calls := readFile(t, logPath)
	lines := strings.Split(strings.TrimSpace(calls), "\n")
	if len(lines) != 2 || lines[0] != "rereadsecrets" || lines[1] != "reload" {
		t.Fatalf("ipsec invocations = %q, want exactly [rereadsecrets reload]", lines)
	}
}

// TestL2TPSyncSecretsConnReloadFailureSurfaces proves the no-swallow
// half of C-4: secrets reread fine but the conn reload fails → the sync
// fails, so the durable queue retries it instead of reporting a sync
// that left zero conns loaded.
func TestL2TPSyncSecretsConnReloadFailureSurfaces(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	seedMigratedIPSecPanel(t)
	seedL2TPUser(t, "c4-fail-user", "pw-c4-2", nil)

	stubIPsecRecording(t, "reload")
	redirectL2TPSecretPaths(t)

	err := NewL2TPService().SyncSecrets()
	if err == nil {
		t.Fatal("SyncSecrets returned nil with a failing conn reload")
	}
	if !strings.Contains(err.Error(), "reload") {
		t.Fatalf("error should mention the conn reload, got: %v", err)
	}
}

// TestIPSecClientSyncTaskReloadsConnections proves the queued
// client-sync path (fixed12's executeIPSecClientSyncTask) reaches the
// same reload: it funnels through SyncSecrets, so a queued ikev2/l2tp
// client sync also leaves the configured conns loaded.
func TestIPSecClientSyncTaskReloadsConnections(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	seedMigratedIPSecPanel(t)
	seedL2TPUser(t, "c4-queue-user", "pw-c4-3", nil)

	logPath := stubIPsecRecording(t)
	redirectL2TPSecretPaths(t)

	if err := executeIPSecClientSyncTask(vpnSyncPayload{ClientName: "c4-queue-user"}); err != nil {
		t.Fatalf("executeIPSecClientSyncTask: %v", err)
	}
	calls := readFile(t, logPath)
	if !strings.Contains(calls, "rereadsecrets") || !strings.Contains(calls, "reload") {
		t.Fatalf("queued client sync ipsec invocations = %q, want rereadsecrets + reload", calls)
	}
}
