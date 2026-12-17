package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// seedMigratedIPSecPanel prepares a test DB in the state a migrated live
// panel has: dbtest.InitDB runs the real migrations, so the default IKEv2
// and L2TP inbounds already exist (created by migrateVpnDefaultInbounds
// from empty settings). It returns those two registry rows.
func seedMigratedIPSecPanel(t *testing.T) (ikev2, l2tp model.VpnInbound) {
	t.Helper()
	db := database.GetDB()
	if err := db.Where("kind = ? AND is_default = ?", model.VpnInboundKindIKEv2, true).First(&ikev2).Error; err != nil {
		t.Fatalf("load default ikev2 inbound: %v", err)
	}
	if err := db.Where("kind = ? AND is_default = ?", model.VpnInboundKindL2TP, true).First(&l2tp).Error; err != nil {
		t.Fatalf("load default l2tp inbound: %v", err)
	}
	return ikev2, l2tp
}

// redirectL2TPSecretPaths points both secrets files into a temp dir and
// returns their paths.
func redirectL2TPSecretPaths(t *testing.T) (chapPath, secretsPath string) {
	t.Helper()
	dir := t.TempDir()
	chapPath = filepath.Join(dir, "ppp", "chap-secrets")
	secretsPath = filepath.Join(dir, "ipsec.secrets")
	oldChap, oldSec := l2tpChapSecretsOverride, l2tpIPSecSecretsOverride
	l2tpChapSecretsOverride = chapPath
	l2tpIPSecSecretsOverride = secretsPath
	t.Cleanup(func() {
		l2tpChapSecretsOverride = oldChap
		l2tpIPSecSecretsOverride = oldSec
	})
	return chapPath, secretsPath
}

func seedL2TPUser(t *testing.T, name, password string, inboundIds []int) {
	t.Helper()
	u := model.L2TPUser{
		Name: name, Password: password, Enable: true,
		InboundIds: model.FormatInboundIds(inboundIds),
	}
	if inboundIds == nil {
		u.InboundIds = ""
	}
	if err := database.GetDB().Create(&u).Error; err != nil {
		t.Fatalf("seed user %s: %v", name, err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// TestL2TPSyncSecretsRendersModuleSettingsPSK covers the legacy fallback
// when an existing inbound has no override. New migrations may generate
// an inbound PSK, so explicitly model the older row here.
func TestL2TPSyncSecretsRendersModuleSettingsPSK(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	ikev2, l2tp := seedMigratedIPSecPanel(t)

	if err := database.GetDB().Model(&l2tp).Update("settings", `{}`).Error; err != nil {
		t.Fatal(err)
	}
	// A legacy configuration with only the module setting saved.
	if err := moduleSettingSet("l2tp_psk", "ModulePSK-123"); err != nil {
		t.Fatalf("set l2tp_psk: %v", err)
	}

	seedL2TPUser(t, "full-user", "pw-full-1", []int{ikev2.Id, l2tp.Id})
	seedL2TPUser(t, "legacy-user", "pw-legacy-1", nil) // empty stored ids = default resolution
	seedL2TPUser(t, "ikev2-only", "pw-ike-1", []int{ikev2.Id})

	chapPath, secretsPath := redirectL2TPSecretPaths(t)
	if err := NewL2TPService().SyncSecrets(); err != nil {
		t.Fatalf("SyncSecrets: %v", err)
	}

	secrets := readFile(t, secretsPath)
	for _, want := range []string{
		`%any %any : PSK "ModulePSK-123"`,
		`full-user : EAP "pw-full-1"`,
		`legacy-user : EAP "pw-legacy-1"`,
		`ikev2-only : EAP "pw-ike-1"`,
	} {
		if !strings.Contains(secrets, want) {
			t.Errorf("ipsec.secrets missing %q\n--- rendered ---\n%s", want, secrets)
		}
	}

	chap := readFile(t, chapPath)
	for _, want := range []string{
		`"full-user" l2tpd "pw-full-1" *`,
		`"legacy-user" l2tpd "pw-legacy-1" *`,
	} {
		if !strings.Contains(chap, want) {
			t.Errorf("chap-secrets missing %q\n--- rendered ---\n%s", want, chap)
		}
	}
	// Pinned deliberately: EntitledInboundIds resolves a stored list
	// that names nothing of a kind to that kind's DEFAULT inbound, so
	// the IKEv2-only user also receives the default L2TP entitlement
	// (one L2TPUser row is the whole IPsec-stack credential set; this
	// is the documented pre-multi-inbound behaviour, not a render drop).
	if !strings.Contains(chap, `"ikev2-only" l2tpd "pw-ike-1" *`) {
		t.Errorf("chap-secrets missing the default-resolved IKEv2-only user\n--- rendered ---\n%s", chap)
	}

	// The atomic route must not leave its temp sibling behind.
	if _, err := os.Stat(secretsPath + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("leftover temp file %s.tmp", secretsPath)
	}
}

// TestL2TPSyncSecretsRendersInboundSettingsPSK covers the mirror image:
// the PSK is set through the unified inbound editor, which persists it
// only inside the L2TP inbound's Settings JSON, while the module setting
// stays empty. The inbound PSK is effectiveL2TPPSK's primary source.
func TestL2TPSyncSecretsRendersInboundSettingsPSK(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	ikev2, l2tp := seedMigratedIPSecPanel(t)

	if err := database.GetDB().Model(&model.VpnInbound{}).
		Where("id = ?", l2tp.Id).
		Update("settings", `{"psk":"InboundPSK-456","dns1":"","dns2":""}`).Error; err != nil {
		t.Fatalf("set inbound psk: %v", err)
	}
	seedL2TPUser(t, "inb-user", "pw-inb-1", []int{ikev2.Id, l2tp.Id})

	_, secretsPath := redirectL2TPSecretPaths(t)
	if err := NewL2TPService().SyncSecrets(); err != nil {
		t.Fatalf("SyncSecrets: %v", err)
	}
	secrets := readFile(t, secretsPath)
	if !strings.Contains(secrets, `%any %any : PSK "InboundPSK-456"`) {
		t.Errorf("ipsec.secrets missing inbound PSK line\n--- rendered ---\n%s", secrets)
	}
	if !strings.Contains(secrets, `inb-user : EAP "pw-inb-1"`) {
		t.Errorf("ipsec.secrets missing EAP line\n--- rendered ---\n%s", secrets)
	}
}

// TestL2TPSyncSecretsWriteFailureSurfaces proves the no-silent-failure
// contract: when ipsec.secrets cannot be written by EITHER route (the
// target is a directory, so the temp+rename route and the direct-write
// fallback both fail), SyncSecrets returns an error instead of the old
// behaviour — reporting success while strongSwan kept stale secrets.
func TestL2TPSyncSecretsWriteFailureSurfaces(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	seedMigratedIPSecPanel(t)
	seedL2TPUser(t, "fail-user", "pw-fail-1", nil)

	_, secretsPath := redirectL2TPSecretPaths(t)
	if err := os.MkdirAll(secretsPath, 0755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	err := NewL2TPService().SyncSecrets()
	if err == nil {
		t.Fatal("SyncSecrets returned nil with an unwritable ipsec.secrets")
	}
	if !strings.Contains(err.Error(), "ipsec.secrets") {
		t.Fatalf("error should name ipsec.secrets, got: %v", err)
	}
}

// TestL2TPSyncSecretsReloadFailureSurfaces proves the rereadsecrets half
// of the contract: with strongSwan's ipsec binary present but the reload
// failing, the error reaches the caller (a written-but-unloaded secrets
// file authenticates nobody new).
func TestL2TPSyncSecretsReloadFailureSurfaces(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	seedMigratedIPSecPanel(t)
	seedL2TPUser(t, "reload-user", "pw-reload-1", nil)

	binDir := t.TempDir()
	stub := filepath.Join(binDir, "ipsec")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatalf("write ipsec stub: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	redirectL2TPSecretPaths(t)
	err := NewL2TPService().SyncSecrets()
	if err == nil {
		t.Fatal("SyncSecrets returned nil with a failing rereadsecrets")
	}
	if !strings.Contains(err.Error(), "rereadsecrets") {
		t.Fatalf("error should mention rereadsecrets, got: %v", err)
	}
}

// TestWriteModuleConfigFileFallback exercises the sandbox-resilient write
// helper directly: the temp sibling blocked (a directory sits at
// <path>.tmp, exactly what a file-level ReadWritePaths whitelist causes
// for real writes) must fall back to a direct write of the target.
func TestWriteModuleConfigFileFallback(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "ipsec.secrets")
	if err := os.MkdirAll(target+".tmp", 0755); err != nil {
		t.Fatalf("block tmp path: %v", err)
	}
	if err := writeModuleConfigFile(target, []byte("payload\n"), 0600); err != nil {
		t.Fatalf("writeModuleConfigFile with blocked tmp: %v", err)
	}
	if got := readFile(t, target); got != "payload\n" {
		t.Fatalf("content = %q, want payload", got)
	}

	// Both routes impossible (parent is a file): the error must surface.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	if err := writeModuleConfigFile(filepath.Join(blocker, "child"), []byte("y"), 0600); err == nil {
		t.Fatal("writeModuleConfigFile returned nil when both routes fail")
	}
}

func TestL2TPModuleSettingUpdatesEffectiveInboundKey(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	_, inbound := seedMigratedIPSecPanel(t)
	db := database.GetDB()
	if err := db.Model(&inbound).Update("settings", `{"psk":"Old-Key","dns1":"192.0.2.53"}`).Error; err != nil {
		t.Fatal(err)
	}
	if err := moduleSettingSet("l2tp_psk", "Old-Key"); err != nil {
		t.Fatal(err)
	}
	if err := saveL2TPModulePSK("New-Key"); err != nil {
		t.Fatal(err)
	}
	_, updated := loadIPSecInbounds()
	st := ParseL2tpInboundSettings(updated)
	if st.PSK != "New-Key" || st.DNS1 != "192.0.2.53" || effectiveL2TPPSK(updated) != "New-Key" || loadL2TPSettings().PSK != "New-Key" {
		t.Fatal("module and effective inbound keys must agree, preserving other inbound settings")
	}
	_, secrets := redirectL2TPSecretPaths(t)
	if err := NewL2TPService().SyncSecrets(); err != nil {
		t.Fatal(err)
	}
	render := readFile(t, secrets)
	if !strings.Contains(render, `PSK "New-Key"`) || strings.Contains(render, `PSK "Old-Key"`) {
		t.Fatal("daemon secrets must use the explicitly updated key")
	}
}

func TestL2TPModuleSettingPreservesIndependentInboundKey(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	_, inbound := seedMigratedIPSecPanel(t)

	// A generated key on a pre-existing inbound is not distinguishable
	// from an independently configured key. Do not rotate either.
	existing := ParseL2tpInboundSettings(&inbound).PSK
	if existing == "" {
		t.Fatal("expected current migration to bootstrap a default key")
	}
	if err := moduleSettingSet("l2tp_psk", "Existing-Module-Key"); err != nil {
		t.Fatal(err)
	}
	if err := saveL2TPModulePSK("Existing-Module-Key"); err != nil {
		t.Fatalf("re-sending the existing module key must be a no-op: %v", err)
	}
	if err := saveL2TPModulePSK("New-Module-Key"); err == nil || !strings.Contains(err.Error(), "Inbounds editor") {
		t.Fatal("a different legacy key must not overwrite an ambiguous inbound override")
	}
	_, updated := loadIPSecInbounds()
	if ParseL2tpInboundSettings(updated).PSK != existing || loadL2TPSettings().PSK != "Existing-Module-Key" {
		t.Fatal("conflict or re-submission changed a saved key")
	}
}
