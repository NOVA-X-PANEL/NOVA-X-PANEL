package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// fixed11 regression tests: the subscription's headline OpenVPN
// download (/{subid}/openvpn.ovpn) used to render the legacy
// settings-driven profile (module endpoint: server IP, port 1194,
// proto tcp) for EVERY identity, ignoring the identity's OpenVPN
// entitlements entirely. An identity entitled only to a named
// inbound-scope inbound received a profile for the (disabled) module
// server it was never entitled to. BuildCombinedProfile must build
// the file from the identity's entitled, enabled inbounds of its own
// scope — the same set /info exposes as openvpn.profiles.

const (
	fakeCAPEM   = "-----BEGIN CERTIFICATE-----\nFAKECA\n-----END CERTIFICATE-----\n"
	fakeCertPEM = "-----BEGIN CERTIFICATE-----\nFAKECERT\n-----END CERTIFICATE-----\n"
	fakeKeyPEM  = "-----BEGIN PRIVATE KEY-----\nFAKEKEY\n-----END PRIVATE KEY-----\n"
)

// writeCombinedCertMaterial drops the CA / client cert / client key
// files readClientCertMaterial embeds into every generated profile.
func writeCombinedCertMaterial(t *testing.T, easyRsaDir, serverDir, userName string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(easyRsaDir, "pki", "issued"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(easyRsaDir, "pki", "private"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(serverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(serverDir, "ca.crt"):                           fakeCAPEM,
		filepath.Join(easyRsaDir, "pki", "issued", userName+".crt"):  fakeCertPEM,
		filepath.Join(easyRsaDir, "pki", "private", userName+".key"): fakeKeyPEM,
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// seedCombinedRegistry replaces the migrated OpenVPN registry with
// exactly the given rows and returns them with ids assigned.
func seedCombinedRegistry(t *testing.T, rows ...*model.VpnInbound) []*model.VpnInbound {
	t.Helper()
	db := database.GetDB()
	if err := db.Where("kind = ?", model.VpnInboundKindOpenVPN).Delete(&model.VpnInbound{}).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		wantEnable := row.Enable
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		if !wantEnable {
			// Enable carries gorm:"default:true": Create drops the
			// false and the struct comes back with the column default
			// applied, so force the intended value afterwards.
			if err := db.Model(row).UpdateColumn("enable", false).Error; err != nil {
				t.Fatal(err)
			}
			row.Enable = false
		}
	}
	return rows
}

func combinedModuleDefault() *model.VpnInbound {
	return &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "module", Scope: model.VpnScopeModule,
		IsDefault: true, Port: 1194, Proto: "tcp", Subnet: "10.8.0.0/24",
		RemoteHost: "198.51.100.119", Enable: true,
	}
}

func combinedInboundDefault() *model.VpnInbound {
	return &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "open-udp", Scope: model.VpnScopeInbound,
		IsDefault: true, Port: 8081, Proto: "udp", Subnet: "10.8.0.0/24",
		RemoteHost: "85.9.106.168", Enable: true,
	}
}

// TestBuildCombinedProfileInboundScopeOnly is the Turkey case: an
// identity entitled ONLY to the inbound-scope open-udp (UDP 8081,
// custom remote host) must get exactly that profile — never the
// module default's 1194/tcp profile.
func TestBuildCombinedProfileInboundScopeOnly(t *testing.T) {
	root := t.TempDir()
	easyRsaDir, serverDir := overrideOpenVPNTree(t, root)
	writeCombinedCertMaterial(t, easyRsaDir, serverDir, "fix11a")
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	rows := seedCombinedRegistry(t, combinedModuleDefault(), combinedInboundDefault())
	openUDP := rows[1]

	user := &model.OpenVPNUser{
		Name: "fix11a", Password: "pw", Scope: model.VpnScopeInbound, Enable: true,
		InboundIds: model.FormatInboundIds([]int{openUDP.Id}),
	}
	svc := NewOpenVPNService()
	combined, err := svc.BuildCombinedProfile(user)
	if err != nil {
		t.Fatalf("BuildCombinedProfile: %v", err)
	}
	if !strings.Contains(combined, "remote 85.9.106.168 8081") {
		t.Fatalf("combined profile must carry the entitled inbound's remote line:\n%s", combined)
	}
	if !strings.Contains(combined, "proto udp") {
		t.Fatalf("combined profile must carry the entitled inbound's proto:\n%s", combined)
	}
	if strings.Contains(combined, "198.51.100.119") || strings.Contains(combined, "1194") {
		t.Fatalf("module default profile leaked into an inbound-scope identity's download:\n%s", combined)
	}
	// A single entitled inbound: the combined file IS the per-inbound
	// download, byte for byte.
	perInbound, err := svc.GetClientConfigForInbound(user, openUDP)
	if err != nil {
		t.Fatalf("GetClientConfigForInbound: %v", err)
	}
	if combined != perInbound {
		t.Fatalf("single-profile combined download must equal the per-inbound download:\ncombined:\n%s\nper-inbound:\n%s", combined, perInbound)
	}
}

// TestBuildCombinedProfileModuleOnly: a legacy module-scope identity
// keeps receiving its module profile(s) — no regression.
func TestBuildCombinedProfileModuleOnly(t *testing.T) {
	root := t.TempDir()
	easyRsaDir, serverDir := overrideOpenVPNTree(t, root)
	writeCombinedCertMaterial(t, easyRsaDir, serverDir, "fix11b")
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	seedCombinedRegistry(t, combinedModuleDefault(), combinedInboundDefault())

	// Empty stored entitlement: resolves to the module scope's default.
	user := &model.OpenVPNUser{
		Name: "fix11b", Password: "pw", Scope: model.VpnScopeModule, Enable: true,
	}
	combined, err := NewOpenVPNService().BuildCombinedProfile(user)
	if err != nil {
		t.Fatalf("BuildCombinedProfile: %v", err)
	}
	if !strings.Contains(combined, "remote 198.51.100.119 1194") || !strings.Contains(combined, "proto tcp") {
		t.Fatalf("module identity must keep its module profile:\n%s", combined)
	}
	if strings.Contains(combined, "85.9.106.168") {
		t.Fatalf("inbound-scope profile leaked into a module identity's download:\n%s", combined)
	}
}

// TestBuildCombinedProfileMultiEntitlement: every entitled, enabled
// inbound appears; disabled and non-entitled inbounds never do.
func TestBuildCombinedProfileMultiEntitlement(t *testing.T) {
	root := t.TempDir()
	easyRsaDir, serverDir := overrideOpenVPNTree(t, root)
	writeCombinedCertMaterial(t, easyRsaDir, serverDir, "fix11c")
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	euTCP := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "eu-tcp", Scope: model.VpnScopeInbound,
		Port: 1196, Proto: "tcp", Subnet: "10.9.0.0/24",
		RemoteHost: "192.0.2.96", Enable: true,
	}
	hidden := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "hidden", Scope: model.VpnScopeInbound,
		Port: 1197, Proto: "udp", Subnet: "10.10.0.0/24",
		RemoteHost: "192.0.2.97", Enable: true,
	}
	off := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "off", Scope: model.VpnScopeInbound,
		Port: 1198, Proto: "udp", Subnet: "10.11.0.0/24",
		RemoteHost: "192.0.2.98", Enable: false,
	}
	rows := seedCombinedRegistry(t, combinedModuleDefault(), combinedInboundDefault(), euTCP, hidden, off)
	openUDP, eu := rows[1], rows[2]

	user := &model.OpenVPNUser{
		Name: "fix11c", Password: "pw", Scope: model.VpnScopeInbound, Enable: true,
		InboundIds: model.FormatInboundIds([]int{openUDP.Id, eu.Id, off.Id}),
	}
	combined, err := NewOpenVPNService().BuildCombinedProfile(user)
	if err != nil {
		t.Fatalf("BuildCombinedProfile: %v", err)
	}
	for _, want := range []string{"remote 85.9.106.168 8081", "remote 192.0.2.96 1196"} {
		if !strings.Contains(combined, want) {
			t.Fatalf("combined profile missing %q:\n%s", want, combined)
		}
	}
	for _, banned := range []string{"192.0.2.97", "1197", "192.0.2.98", "1198", "198.51.100.119"} {
		if strings.Contains(combined, banned) {
			t.Fatalf("combined profile must not contain %q (non-entitled/disabled/other-scope):\n%s", banned, combined)
		}
	}
	if n := strings.Count(combined, "client\ndev tun"); n != 2 {
		t.Fatalf("combined profile must hold exactly 2 full profiles, got %d:\n%s", n, combined)
	}
}

// TestBuildCombinedProfileOnlyDisabledEntitled: an identity whose
// only entitled inbound is disabled has no profile to download.
func TestBuildCombinedProfileOnlyDisabledEntitled(t *testing.T) {
	root := t.TempDir()
	easyRsaDir, serverDir := overrideOpenVPNTree(t, root)
	writeCombinedCertMaterial(t, easyRsaDir, serverDir, "fix11d")
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	off := combinedInboundDefault()
	off.Enable = false
	rows := seedCombinedRegistry(t, combinedModuleDefault(), off)

	user := &model.OpenVPNUser{
		Name: "fix11d", Password: "pw", Scope: model.VpnScopeInbound, Enable: true,
		InboundIds: model.FormatInboundIds([]int{rows[1].Id}),
	}
	if _, err := NewOpenVPNService().BuildCombinedProfile(user); !errors.Is(err, ErrNoEntitledOpenVPNInbound) {
		t.Fatalf("BuildCombinedProfile error = %v, want ErrNoEntitledOpenVPNInbound", err)
	}
}

// TestBuildCombinedProfileNoRegistryFallback: with no registry rows
// at all (pre-registry install), the historic settings-driven profile
// is served unchanged.
func TestBuildCombinedProfileNoRegistryFallback(t *testing.T) {
	root := t.TempDir()
	easyRsaDir, serverDir := overrideOpenVPNTree(t, root)
	writeCombinedCertMaterial(t, easyRsaDir, serverDir, "fix11e")
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	seedCombinedRegistry(t) // wipes the OpenVPN registry entirely
	for k, v := range map[string]string{
		"openvpn_remote_host": "192.0.2.55",
		"openvpn_remote_port": "1194",
		"openvpn_proto":       "tcp",
	} {
		if err := db.Create(&model.Setting{Key: k, Value: v}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// GetClientConfig resolves the user row by name.
	if err := db.Create(&model.OpenVPNUser{
		Name: "fix11e", Password: "pw", Scope: model.VpnScopeInbound, Enable: true,
	}).Error; err != nil {
		t.Fatal(err)
	}

	user := &model.OpenVPNUser{Name: "fix11e", Password: "pw", Scope: model.VpnScopeInbound, Enable: true}
	combined, err := NewOpenVPNService().BuildCombinedProfile(user)
	if err != nil {
		t.Fatalf("BuildCombinedProfile: %v", err)
	}
	if !strings.Contains(combined, "remote 192.0.2.55 1194") {
		t.Fatalf("pre-registry install must keep the settings-driven profile:\n%s", combined)
	}
}
