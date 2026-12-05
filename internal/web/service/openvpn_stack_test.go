package service

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// fixed9 regression tests: OpenVPN client operations must be gated on
// the shared easy-rsa PKI — never on a daemon's server.conf — and must
// never install the stack implicitly. The live failure behind this
// round (Turkey): the PKI was complete, but /etc/openvpn/server/
// server.conf did not exist (multi-inbound host, per-daemon configs),
// so every client create ran a full inline auto-install that died on
// the host's degraded dbus and failed the attach wholesale.

// overrideOpenVPNTree points the service's stack paths at a synthetic
// tree under root for the duration of the test.
func overrideOpenVPNTree(t *testing.T, root string) (easyRsaDir, serverDir string) {
	t.Helper()
	easyRsaDir = filepath.Join(root, "easy-rsa")
	serverDir = filepath.Join(root, "server")
	oldEasy, oldSrvDir, oldConf, oldCrl, oldCcd := defaultEasyRsaDir, defaultServerDir, defaultServerConf, openVPNCrlPath, ccdDirOverride
	defaultEasyRsaDir = easyRsaDir
	defaultServerDir = serverDir
	defaultServerConf = filepath.Join(serverDir, "server.conf")
	openVPNCrlPath = filepath.Join(serverDir, "crl.pem")
	ccdDirOverride = filepath.Join(root, "ccd")
	t.Cleanup(func() {
		defaultEasyRsaDir, defaultServerDir, defaultServerConf, openVPNCrlPath, ccdDirOverride = oldEasy, oldSrvDir, oldConf, oldCrl, oldCcd
	})
	return easyRsaDir, serverDir
}

// easyRsaSourceDir locates a real easy-rsa installation to copy the
// tooling (script + config templates) from.
func easyRsaSourceDir(t *testing.T) string {
	t.Helper()
	for _, cand := range []string{"/usr/share/easy-rsa", "/usr/local/share/easy-rsa", "/etc/openvpn/easy-rsa"} {
		if fileExists(filepath.Join(cand, "easyrsa")) && fileExists(filepath.Join(cand, "openssl-easyrsa.cnf")) {
			return cand
		}
	}
	t.Skip("no easy-rsa installation available to copy tooling from")
	return ""
}

// buildOpenSSLStylePKI assembles a PKI the way the panel's installer
// (and Turkey's deployment) does: the CA is generated with raw openssl
// and copied into the easy-rsa PKI. Deliberately ABSENT — the exact
// Turkey state the fix must serve: no server/server.conf, no
// pki/crl.pem, and none of the easy-rsa CA-database scaffolding
// (index.txt.attr, serial, certs_by_serial) that gen-crl requires.
func buildOpenSSLStylePKI(t *testing.T, easyRsaDir string) {
	t.Helper()
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl binary not available")
	}
	src := easyRsaSourceDir(t)
	pki := filepath.Join(easyRsaDir, "pki")
	for _, d := range []string{"reqs", "issued", "private", "inline"} {
		if err := os.MkdirAll(filepath.Join(pki, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	copyFile := func(name string) {
		data, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatalf("read easy-rsa asset %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(easyRsaDir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	copyFile("easyrsa")
	copyFile("openssl-easyrsa.cnf")
	if err := copyDir(filepath.Join(src, "x509-types"), filepath.Join(easyRsaDir, "x509-types")); err != nil {
		t.Fatalf("copy x509-types: %v", err)
	}
	if err := os.WriteFile(filepath.Join(easyRsaDir, "vars"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("openssl", "req", "-new", "-x509", "-days", "3650", "-nodes",
		"-newkey", "rsa:2048",
		"-keyout", filepath.Join(pki, "private", "ca.key"),
		"-out", filepath.Join(pki, "ca.crt"),
		"-subj", "/CN=OpenVPN-CA")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate CA: %v (%s)", err, out)
	}
	// The scaffolding the openssl path DOES leave behind.
	if err := os.WriteFile(filepath.Join(pki, "index.txt"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pki, "crlnumber"), []byte("01\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func copyDir(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func countTreeFiles(t *testing.T, root string) int {
	t.Helper()
	n := 0
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func TestOpenVPNStackReadyTruthTable(t *testing.T) {
	root := t.TempDir()
	easyRsaDir, _ := overrideOpenVPNTree(t, root)
	pki := filepath.Join(easyRsaDir, "pki")

	if openVPNStackReady() {
		t.Fatal("empty tree must not be ready")
	}
	if err := os.MkdirAll(filepath.Join(pki, "private"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pki, "ca.crt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if openVPNStackReady() {
		t.Fatal("CA cert without CA key must not be ready")
	}
	if err := os.WriteFile(filepath.Join(pki, "private", "ca.key"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// PKI alone is enough when an issuance path exists: easy-rsa here,
	// otherwise the openssl fallback (present on any realistic host).
	if _, err := exec.LookPath("openssl"); err == nil && !openVPNStackReady() {
		t.Fatal("PKI + openssl fallback must be ready even without the easyrsa script")
	}
	if err := os.WriteFile(filepath.Join(easyRsaDir, "easyrsa"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !openVPNStackReady() {
		t.Fatal("PKI + easyrsa must be ready")
	}
	// Readiness must never consult a daemon server config: none exists
	// in this tree (no server dir at all) and the verdict is still
	// ready; conversely a server.conf on its own proves nothing.
	if err := os.Remove(filepath.Join(pki, "private", "ca.key")); err != nil {
		t.Fatal(err)
	}
	if openVPNStackReady() {
		t.Fatal("missing CA key must not be ready")
	}
}

// TestOpenVPNClientOpsTurkeyState is the headline regression: PKI
// complete, server/server.conf ABSENT, pki/crl.pem ABSENT, no easy-rsa
// CA-database scaffolding. Client creation (both surfaces) and CRL
// regeneration must all succeed, and no install may run as a side
// effect (the server dir must stay exactly as it was: one unrelated
// per-daemon config, nothing else).
func TestOpenVPNClientOpsTurkeyState(t *testing.T) {
	root := t.TempDir()
	easyRsaDir, serverDir := overrideOpenVPNTree(t, root)
	buildOpenSSLStylePKI(t, easyRsaDir)

	// Turkey's server dir: per-daemon configs live here, but there is
	// no server.conf and no CA copies.
	if err := os.MkdirAll(serverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyConf := []byte("port 8081\nproto udp\ndev tun\n")
	if err := os.WriteFile(filepath.Join(serverDir, "open.conf"), legacyConf, 0o644); err != nil {
		t.Fatal(err)
	}

	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	svc := NewOpenVPNService()

	// The unified attach path — the exact call that failed on Turkey.
	if err := svc.AddClientWithSub("fix9turkey", "pw", 0, 0, 0, "sub-fix9-turkey", "fix9@example.com"); err != nil {
		t.Fatalf("AddClientWithSub in Turkey state: %v", err)
	}
	crtFile := filepath.Join(easyRsaDir, "pki", "issued", "fix9turkey.crt")
	if !fileExists(crtFile) {
		t.Fatalf("client certificate was not issued into the PKI (missing %s)", crtFile)
	}
	var row model.OpenVPNUser
	if err := db.Where("name = ?", "fix9turkey").First(&row).Error; err != nil {
		t.Fatalf("client row not created: %v", err)
	}

	// The module surface path shares the same gate.
	if err := svc.AddClient("fix9module", "pw", 0, 0, 0); err != nil {
		t.Fatalf("AddClient in Turkey state: %v", err)
	}
	if !fileExists(filepath.Join(easyRsaDir, "pki", "issued", "fix9module.crt")) {
		t.Fatal("module client certificate was not issued")
	}

	// CRL regeneration from a no-CRL state: gen-crl must CREATE
	// pki/crl.pem (via the scaffolded CA database), not fail on its
	// absence, and the published copy must be a parseable CRL issued
	// by the PKI's CA.
	if err := svc.regenerateOpenVPNCRL(context.Background()); err != nil {
		t.Fatalf("regenerate CRL in Turkey state: %v", err)
	}
	if !fileExists(filepath.Join(easyRsaDir, "pki", "crl.pem")) {
		t.Fatal("gen-crl did not create pki/crl.pem")
	}
	published, err := os.ReadFile(openVPNCrlPath)
	if err != nil {
		t.Fatalf("CRL was not published: %v", err)
	}
	block, _ := pem.Decode(published)
	if block == nil {
		t.Fatal("published CRL is not PEM")
	}
	crl, err := x509.ParseRevocationList(block.Bytes)
	if err != nil {
		t.Fatalf("published CRL does not parse: %v", err)
	}
	if crl.Issuer.CommonName != "OpenVPN-CA" {
		t.Fatalf("CRL issuer = %q, want the PKI CA", crl.Issuer.CommonName)
	}
	// The scaffolding gen-crl needed is now in place for later easy-rsa
	// operations (revoke / build-*-full share verify_ca_init).
	for _, f := range []string{"index.txt.attr", "serial", "crlnumber"} {
		if !fileExists(filepath.Join(easyRsaDir, "pki", f)) {
			t.Fatalf("CA-database scaffold %s was not created", f)
		}
	}
	if info, err := os.Stat(filepath.Join(easyRsaDir, "pki", "certs_by_serial")); err != nil || !info.IsDir() {
		t.Fatal("certs_by_serial scaffold dir was not created")
	}

	// No implicit installation happened anywhere along the way: the
	// server dir holds only the unrelated daemon config plus the CRL
	// the regeneration published there (its documented home). None of
	// the installer's artifacts (server.conf, CA copies, daemon certs)
	// may appear.
	entries, err := os.ReadDir(serverDir)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"open.conf": true, "crl.pem": true}
	for _, e := range entries {
		if !allowed[e.Name()] {
			t.Fatalf("server dir gained %q during client operations (implicit install?)", e.Name())
		}
	}
}

// TestOpenVPNClientOpsNoStack: with no PKI at all, client operations
// return the one clear not-installed error and create NOTHING — no
// package installation, no PKI scaffolding, no files at all.
func TestOpenVPNClientOpsNoStack(t *testing.T) {
	root := t.TempDir()
	overrideOpenVPNTree(t, root)
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewOpenVPNService()

	before := countTreeFiles(t, root)
	err := svc.AddClientWithSub("nostack", "pw", 0, 0, 0, "sub-nostack", "nostack@example.com")
	if !errors.Is(err, errOpenVPNStackNotInstalled) {
		t.Fatalf("AddClientWithSub error = %v, want errOpenVPNStackNotInstalled", err)
	}
	if !strings.Contains(err.Error(), "not installed") || !strings.Contains(err.Error(), "Install OpenVPN") {
		t.Fatalf("error must name the explicit install action: %v", err)
	}
	if err := svc.AddClient("nostack2", "pw", 0, 0, 0); !errors.Is(err, errOpenVPNStackNotInstalled) {
		t.Fatalf("AddClient error = %v, want errOpenVPNStackNotInstalled", err)
	}
	if got := countTreeFiles(t, root); got != before {
		t.Fatalf("client operations created %d files on an uninstalled stack (implicit install side effects)", got-before)
	}
}

func TestOpenVPNGenCRLScriptScaffolding(t *testing.T) {
	script := openVPNGenCRLScript()
	for _, want := range []string{
		"index.txt.attr",           // verify_ca_init requirement the openssl-built PKI lacks
		"unique_subject = no",      // easy-rsa's canonical content for it
		"pki/serial",               // ... as is the serial file
		"certs_by_serial",          // ... and the certs_by_serial directory
		"./easyrsa --batch gen-crl", // generation still happens via easy-rsa
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("gen-crl script missing %q:\n%s", want, script)
		}
	}
}

// TestEnqueueOpenVPNInstall pins the explicit install's queue shape:
// a durable task the worker drains, keyed apart from any real inbound.
func TestEnqueueOpenVPNInstall(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	if err := EnqueueOpenVPNInstall(1195, "udp"); err != nil {
		t.Fatalf("enqueue install: %v", err)
	}
	// A second request supersedes the first (one live task per key).
	if err := EnqueueOpenVPNInstall(1194, "tcp"); err != nil {
		t.Fatalf("enqueue install (2nd): %v", err)
	}
	var tasks []model.VpnSyncTask
	if err := db.Find(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected exactly one queued install task, got %d", len(tasks))
	}
	task := tasks[0]
	if task.Kind != model.VpnInboundKindOpenVPN || task.Action != model.VpnSyncActionInstall || task.InboundId != 0 {
		t.Fatalf("unexpected install task shape: %+v", task)
	}
	if !strings.Contains(task.Payload, `"installPort":1194`) || !strings.Contains(task.Payload, `"installProto":"tcp"`) {
		t.Fatalf("install payload does not carry the latest request: %s", task.Payload)
	}
}
