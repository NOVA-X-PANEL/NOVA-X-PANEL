package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// fixed13 contract tests: OpenVPN username+password are OPTIONAL in
// the unified client flow. No credential entry (or an empty one)
// creates a certificate-only row (CertOnly marker, empty stored
// password); a complete pair creates a username+password row with
// exactly those credentials; a mixed entry is an error and creates
// nothing. Mode is only ever written explicitly — never inferred
// from an empty password at auth/render time.

func fixed13OvpnRow(t *testing.T, subId string) model.OpenVPNUser {
	t.Helper()
	var row model.OpenVPNUser
	if err := database.GetDB().Where("sub_id = ?", subId).First(&row).Error; err != nil {
		t.Fatalf("openvpn row for %s: %v", subId, err)
	}
	return row
}

func TestFixed13CreateMatrix(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	ovpnDef, ocDef, _, _ := unifiedDefaults(t)
	svc := &UnifiedClientService{ops: attachStubOps()}
	sel := func() *ClientVpnInboundSelection {
		return selectionOf(
			model.VpnInboundKindOpenVPN, []int{ovpnDef.Id},
			model.VpnInboundKindOpenConnect, []int{ocDef.Id},
		)
	}

	// (a) No credential entry at all -> certificate-only OpenVPN row;
	// the shared password still serves OpenConnect.
	res, err := svc.AttachModulesToClient("certa@x", "sub-f13-a", "sharedpw", 0, 0, 0, sel(), nil, 0)
	if err != nil {
		t.Fatalf("attach (no creds): %v", err)
	}
	row := fixed13OvpnRow(t, "sub-f13-a")
	if !row.CertOnly || row.Password != "" {
		t.Fatalf("no-creds row = certOnly %v password %q, want cert-only with empty password", row.CertOnly, row.Password)
	}
	var oc model.OpenConnectUser
	if err := database.GetDB().Where("sub_id = ?", "sub-f13-a").First(&oc).Error; err != nil {
		t.Fatalf("openconnect row: %v", err)
	}
	if oc.Password != res.Password || oc.Password != "sharedpw" {
		t.Fatalf("openconnect row password = %q, want the shared password", oc.Password)
	}

	// (b) Entry present with both fields empty -> certificate-only.
	if _, err := svc.AttachModulesToClient("certb@x", "sub-f13-b", "", 0, 0, 0, sel(),
		&ClientVpnCredentials{OpenVPN: &ModuleCredentials{}}, 0); err != nil {
		t.Fatalf("attach (empty entry): %v", err)
	}
	if row := fixed13OvpnRow(t, "sub-f13-b"); !row.CertOnly || row.Password != "" {
		t.Fatalf("empty-entry row = certOnly %v password %q, want cert-only", row.CertOnly, row.Password)
	}

	// (c) Both filled -> userpass row with exactly those credentials.
	if _, err := svc.AttachModulesToClient("certc@x", "sub-f13-c", "sharedpw", 0, 0, 0, sel(),
		&ClientVpnCredentials{OpenVPN: &ModuleCredentials{Username: "vpn_c", Password: "pw-c"}}, 0); err != nil {
		t.Fatalf("attach (filled entry): %v", err)
	}
	if row := fixed13OvpnRow(t, "sub-f13-c"); row.CertOnly || row.Name != "vpn_c" || row.Password != "pw-c" {
		t.Fatalf("filled-entry row = %+v, want userpass vpn_c/pw-c", row)
	}

	// (d) Mixed entries -> error, nothing created.
	for i, creds := range []*ClientVpnCredentials{
		{OpenVPN: &ModuleCredentials{Username: "only-name"}},
		{OpenVPN: &ModuleCredentials{Password: "only-pw"}},
	} {
		sub := "sub-f13-mixed"
		if _, err := svc.AttachModulesToClient("mixed@x", sub, "", 0, 0, 0, sel(), creds, 0); err == nil {
			t.Fatalf("mixed entry %d: expected an error", i)
		}
		var count int64
		database.GetDB().Model(&model.OpenVPNUser{}).Where("sub_id = ?", sub).Count(&count)
		if count != 0 {
			t.Fatalf("mixed entry %d created an OpenVPN row", i)
		}
		database.GetDB().Model(&model.OpenConnectUser{}).Where("sub_id = ?", sub).Count(&count)
		if count != 0 {
			t.Fatalf("mixed entry %d created an OpenConnect row (validation must precede creation)", i)
		}
	}

	// (e) Service-level guards on CreateUnifiedClient directly:
	// certOnly + explicit is contradictory; explicit-but-mixed refuses.
	base := UnifiedClientRequest{
		Name: "direct13", SubId: "sub-f13-e", OpenVPNInboundIds: []int{ovpnDef.Id},
	}
	req := base
	req.OpenVPNCertOnly, req.OpenVPNExplicitCreds = true, true
	req.OpenVPNName, req.OpenVPNPassword = "x", "y"
	if _, err := svc.CreateUnifiedClient(req, 0); err == nil {
		t.Fatal("certOnly+explicit: expected an error")
	}
	req = base
	req.OpenVPNExplicitCreds = true
	req.OpenVPNName, req.OpenVPNPassword = "only-name", ""
	if _, err := svc.CreateUnifiedClient(req, 0); err == nil {
		t.Fatal("explicit mixed: expected an error")
	}
	// A direct caller that sets neither flag keeps the legacy
	// shared-identity behaviour (the standalone unified endpoint).
	req = base
	req.Password = "legacy-shared"
	res2, err := svc.CreateUnifiedClient(req, 0)
	if err != nil {
		t.Fatalf("direct legacy create: %v", err)
	}
	if row := fixed13OvpnRow(t, "sub-f13-e"); row.CertOnly || row.Password != res2.Password {
		t.Fatalf("direct legacy row = %+v, want userpass with the shared password", row)
	}
}

func TestFixed13EditTransitions(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	ovpnDef, _, _, _ := unifiedDefaults(t)
	svc := &UnifiedClientService{ops: attachStubOps()}
	sel := selectionOf(model.VpnInboundKindOpenVPN, []int{ovpnDef.Id})
	sync := func(subId, email string, creds *ClientVpnCredentials) error {
		return svc.SyncClientVpnAttachments(subId, email, sel, creds, 0, 0, 0, 0)
	}

	// Start userpass via explicit credentials.
	if _, err := svc.AttachModulesToClient("edit@x", "sub-f13-edit", "", 0, 0, 0, sel,
		&ClientVpnCredentials{OpenVPN: &ModuleCredentials{Username: "vpn_edit", Password: "first-pw"}}, 0); err != nil {
		t.Fatalf("attach: %v", err)
	}

	// userpass -> cert-only: marker set, password cleared, name fixed.
	if err := sync("sub-f13-edit", "edit@x", &ClientVpnCredentials{OpenVPN: &ModuleCredentials{Username: "vpn_edit", CertOnly: true}}); err != nil {
		t.Fatalf("sync to cert-only: %v", err)
	}
	if row := fixed13OvpnRow(t, "sub-f13-edit"); !row.CertOnly || row.Password != "" || row.Name != "vpn_edit" {
		t.Fatalf("after cert-only switch: %+v", row)
	}

	// Plain edit of a cert-only user (no credential entry) keeps mode.
	if err := sync("sub-f13-edit", "edit@x", nil); err != nil {
		t.Fatalf("plain sync: %v", err)
	}
	if row := fixed13OvpnRow(t, "sub-f13-edit"); !row.CertOnly {
		t.Fatalf("plain edit flipped mode: %+v", row)
	}

	// cert-only -> userpass: a new password sets userpass mode.
	if err := sync("sub-f13-edit", "edit@x", &ClientVpnCredentials{OpenVPN: &ModuleCredentials{Username: "vpn_edit", Password: "second-pw"}}); err != nil {
		t.Fatalf("sync to userpass: %v", err)
	}
	if row := fixed13OvpnRow(t, "sub-f13-edit"); row.CertOnly || row.Password != "second-pw" {
		t.Fatalf("after userpass switch: %+v", row)
	}

	// Plain edit with the stored password resubmitted keeps userpass.
	if err := sync("sub-f13-edit", "edit@x", &ClientVpnCredentials{OpenVPN: &ModuleCredentials{Username: "vpn_edit", Password: "second-pw"}}); err != nil {
		t.Fatalf("resubmit sync: %v", err)
	}
	if row := fixed13OvpnRow(t, "sub-f13-edit"); row.CertOnly || row.Password != "second-pw" {
		t.Fatalf("after resubmit: %+v", row)
	}

	// GetClientOpenVPNCredentials hydrates the toggle state.
	creds, ok := svc.GetClientOpenVPNCredentials("sub-f13-edit", "edit@x")
	if !ok || creds.CertOnly || creds.Password != "second-pw" {
		t.Fatalf("hydrated creds = %+v ok=%v", creds, ok)
	}

	// Create-on-edit with no creds -> certificate-only row (the old
	// code invented a generated password here).
	if err := svc.SyncClientVpnAttachments("sub-f13-late", "late@x", sel, nil, 0, 0, 0, 0); err != nil {
		t.Fatalf("sync create-on-edit: %v", err)
	}
	if row := fixed13OvpnRow(t, "sub-f13-late"); !row.CertOnly || row.Password != "" {
		t.Fatalf("create-on-edit row = %+v, want cert-only", row)
	}

	// Create-on-edit with a mixed entry -> error, no row.
	if err := svc.SyncClientVpnAttachments("sub-f13-late2", "late2@x", sel,
		&ClientVpnCredentials{OpenVPN: &ModuleCredentials{Username: "only-name"}}, 0, 0, 0, 0); err == nil {
		t.Fatal("create-on-edit mixed: expected an error")
	}
	var count int64
	database.GetDB().Model(&model.OpenVPNUser{}).Where("sub_id = ?", "sub-f13-late2").Count(&count)
	if count != 0 {
		t.Fatal("create-on-edit mixed created a row")
	}
}

func TestFixed13Profiles(t *testing.T) {
	root := t.TempDir()
	easyRsaDir, serverDir := overrideOpenVPNTree(t, root)
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	rows := seedCombinedRegistry(t, combinedInboundDefault())
	ib := rows[0]

	for _, u := range []model.OpenVPNUser{
		{Name: "f13cert", Password: "", CertOnly: true, Scope: model.VpnScopeInbound, Enable: true, SubId: "sub-f13-cert", InboundIds: model.FormatInboundIds([]int{ib.Id})},
		{Name: "f13pass", Password: "pw-pass", Scope: model.VpnScopeInbound, Enable: true, SubId: "sub-f13-pass", InboundIds: model.FormatInboundIds([]int{ib.Id})},
	} {
		u := u
		writeCombinedCertMaterial(t, easyRsaDir, serverDir, u.Name)
		if err := db.Create(&u).Error; err != nil {
			t.Fatalf("seed %s: %v", u.Name, err)
		}
	}

	svc := NewOpenVPNService()
	renderAll := func(name string) map[string]string {
		var user model.OpenVPNUser
		if err := db.Where("name = ?", name).First(&user).Error; err != nil {
			t.Fatalf("load %s: %v", name, err)
		}
		out := map[string]string{}
		p, err := svc.GetClientConfigForInbound(&user, ib)
		if err != nil {
			t.Fatalf("per-inbound %s: %v", name, err)
		}
		out["per-inbound"] = p
		p, err = svc.BuildCombinedProfile(&user)
		if err != nil {
			t.Fatalf("combined %s: %v", name, err)
		}
		out["combined"] = p
		p, err = svc.GetClientConfig(name, "203.0.113.9", 1194, true)
		if err != nil {
			t.Fatalf("legacy %s: %v", name, err)
		}
		out["legacy"] = p
		return out
	}

	for kind, profile := range renderAll("f13cert") {
		if strings.Contains(profile, "auth-user-pass") {
			t.Fatalf("cert-only %s profile contains auth-user-pass:\n%s", kind, profile)
		}
		if !strings.Contains(profile, "<cert>") {
			t.Fatalf("cert-only %s profile lost its certificate block:\n%s", kind, profile)
		}
	}
	for kind, profile := range renderAll("f13pass") {
		if !strings.Contains(profile, "auth-user-pass") {
			t.Fatalf("userpass %s profile lost auth-user-pass:\n%s", kind, profile)
		}
	}
}

func TestFixed13DaemonConfigRender(t *testing.T) {
	ib := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "cfg13", Port: 1194, Proto: "udp", Subnet: "10.8.0.0/24"}

	userpass := RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: "userpass"})
	for _, want := range []string{"verify-client-cert optional", "auth-user-pass-optional", "crl-verify " + openVPNCrlPath} {
		if !strings.Contains(userpass, want) {
			t.Fatalf("userpass config missing %q:\n%s", want, userpass)
		}
	}
	if strings.Contains(userpass, "verify-client-cert none") {
		t.Fatalf("userpass config still renders verify-client-cert none:\n%s", userpass)
	}
	// username-as-common-name must NOT come back: it empties the
	// session common_name for certificate-only clients (no username
	// presented), and the connect hook then rejects them with
	// "User '' not in DB". The session identity is the certificate CN.
	if strings.Contains(userpass, "username-as-common-name") {
		t.Fatalf("userpass config renders username-as-common-name (breaks cert-only connect):\n%s", userpass)
	}

	for _, mode := range []string{"cert", "certpass"} {
		cfg := RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: mode})
		if strings.Contains(cfg, "auth-user-pass-optional") || strings.Contains(cfg, "verify-client-cert") {
			t.Fatalf("%s config changed by fixed13:\n%s", mode, cfg)
		}
		if !strings.Contains(cfg, "crl-verify "+openVPNCrlPath) {
			t.Fatalf("%s config lost crl-verify:\n%s", mode, cfg)
		}
	}
	if cfg := RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: "cert"}); strings.Contains(cfg, "auth-user-pass-verify") {
		t.Fatalf("cert config gained hooks:\n%s", cfg)
	}
}

func TestFixed13LegacyPatcher(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, "server.conf")
	// The pre-fixed13 shape: the none directive the old patcher
	// forced, and no auth-user-pass-optional (it deleted that line).
	legacy := "port 1194\nverify-client-cert none\nduplicate-cn\n"
	if err := os.WriteFile(conf, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		cmd := exec.Command(bash, "-c", openvpnLegacyConfigPatchScript)
		cmd.Env = append(os.Environ(), "OVPN_LEGACY_CONF_PATHS="+conf)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("patcher run: %v (%s)", err, out)
		}
		data, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	got := run()
	for _, want := range []string{"verify-client-cert optional", "auth-user-pass-optional", "auth-user-pass-verify"} {
		if !strings.Contains(got, want) {
			t.Fatalf("patched config missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "verify-client-cert none") {
		t.Fatalf("patched config still forces verify-client-cert none:\n%s", got)
	}
	if strings.Contains(got, "username-as-common-name") {
		t.Fatalf("patched config gained username-as-common-name:\n%s", got)
	}
	if again := run(); again != got {
		t.Fatalf("patcher is not idempotent:\nfirst:\n%s\nsecond:\n%s", got, again)
	}
	if strings.Contains(openvpnLegacyConfigPatchScript, "'/auth-user-pass-optional/d'") {
		t.Fatal("patcher still deletes auth-user-pass-optional")
	}

	// A config a previous revision already poisoned with
	// username-as-common-name must have the directive stripped (it
	// empties the common_name of certificate-only sessions), and the
	// strip itself must be idempotent.
	poisoned := filepath.Join(dir, "server2.conf")
	poisonedBody := "port 1194\nverify-client-cert optional\nauth-user-pass-optional\nusername-as-common-name\nduplicate-cn\n"
	if err := os.WriteFile(poisoned, []byte(poisonedBody), 0o644); err != nil {
		t.Fatal(err)
	}
	runOn := func(path string) string {
		cmd := exec.Command(bash, "-c", openvpnLegacyConfigPatchScript)
		cmd.Env = append(os.Environ(), "OVPN_LEGACY_CONF_PATHS="+path)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("patcher run on %s: %v (%s)", path, err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	stripped := runOn(poisoned)
	if strings.Contains(stripped, "username-as-common-name") {
		t.Fatalf("patcher did not strip username-as-common-name:\n%s", stripped)
	}
	if again := runOn(poisoned); again != stripped {
		t.Fatalf("strip is not idempotent:\nfirst:\n%s\nsecond:\n%s", stripped, again)
	}
}
