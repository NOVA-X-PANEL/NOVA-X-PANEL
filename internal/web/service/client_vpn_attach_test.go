package service

import (
	"errors"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// attachStubOps extends the unified stub operations with the
// entitlement setters SyncClientVpnAttachments uses: plain DB writes of
// the stored entitlement, which is exactly what the real setters
// persist before their daemon re-syncs.
func attachStubOps() unifiedModuleOps {
	ops := unifiedStubOps()
	ops.setOpenVPNInbounds = func(name string, ids []int) error {
		return database.GetDB().Model(&model.OpenVPNUser{}).
			Where("name = ?", name).Update("inbound_ids", model.FormatInboundIds(ids)).Error
	}
	ops.setOpenConnectInbounds = func(name string, ids []int) error {
		return database.GetDB().Model(&model.OpenConnectUser{}).
			Where("name = ?", name).Update("inbound_ids", model.FormatInboundIds(ids)).Error
	}
	ops.setIPSecInbounds = func(name string, ids []int) error {
		return database.GetDB().Model(&model.L2TPUser{}).
			Where("name = ?", name).Update("inbound_ids", model.FormatInboundIds(ids)).Error
	}
	ops.setOpenVPNPassword = func(name string, password string) error {
		// Faithful to the real op: setting a password also clears
		// certificate-only mode.
		return database.GetDB().Model(&model.OpenVPNUser{}).
			Where("name = ?", name).Updates(map[string]any{"password": password, "cert_only": false}).Error
	}
	ops.setOpenVPNCertOnly = func(name string) error {
		return database.GetDB().Model(&model.OpenVPNUser{}).
			Where("name = ?", name).Updates(map[string]any{"cert_only": true, "password": ""}).Error
	}
	return ops
}

func selectionOf(kv ...any) *ClientVpnInboundSelection {
	sel := &ClientVpnInboundSelection{}
	for i := 0; i+1 < len(kv); i += 2 {
		kind := kv[i].(string)
		ids := kv[i+1].([]int)
		sel.MarkPresent(kind)
		switch kind {
		case model.VpnInboundKindOpenVPN:
			sel.OpenVPN = ids
		case model.VpnInboundKindOpenConnect:
			sel.OpenConnect = ids
		case model.VpnInboundKindIKEv2:
			sel.IKEv2 = ids
		case model.VpnInboundKindL2TP:
			sel.L2TP = ids
		}
	}
	return sel
}

// TestAttachModulesToClientMixedSelection: the Clients-form create path
// provisions every selected module kind with the Xray client's own
// identity (shared SubId, email-derived name, byte plan mapped to GB).
func TestAttachModulesToClientMixedSelection(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	ovpnDef, ocDef, ikev2Def, l2tpDef := unifiedDefaults(t)

	second := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "eu-west", Remark: "EU",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
	}
	if err := NewVpnInboundService().CreateInbound(second); err != nil {
		t.Fatalf("CreateInbound(second): %v", err)
	}

	svc := &UnifiedClientService{ops: attachStubOps()}
	const gib = int64(1024 * 1024 * 1024)
	res, err := svc.AttachModulesToClient(
		"Alice@Example.com", "subid00000000001", "", 50*gib, 1899999999000, 2,
		selectionOf(
			model.VpnInboundKindOpenVPN, []int{ovpnDef.Id, second.Id},
			model.VpnInboundKindOpenConnect, []int{ocDef.Id},
			model.VpnInboundKindIKEv2, []int{ikev2Def.Id},
			model.VpnInboundKindL2TP, []int{l2tpDef.Id},
		), nil, 7)
	if err != nil {
		t.Fatalf("AttachModulesToClient: %v", err)
	}
	// The module name is the sanitized email (lowercased, @/. → _).
	const wantName = "alice_example_com"
	if res.Name != wantName {
		t.Fatalf("module name = %q, want %q", res.Name, wantName)
	}
	if res.SubId != "subid00000000001" {
		t.Fatalf("result subId = %q", res.SubId)
	}
	hex16 := regexp.MustCompile(`^[0-9a-f]{16}$`)
	if !hex16.MatchString(res.Password) {
		t.Fatalf("generated module password %q is not 16 hex chars", res.Password)
	}

	var ovpn model.OpenVPNUser
	if err := db.Where("name = ?", wantName).First(&ovpn).Error; err != nil {
		t.Fatalf("openvpn row: %v", err)
	}
	// fixed13 flip: this create submits NO OpenVPN credential entry,
	// which is now the explicit certificate-only choice — the OpenVPN
	// row carries no password and the CertOnly marker, while the
	// shared generated password still serves the other modules
	// (asserted below). Pre-fix this row carried the shared password.
	if ovpn.SubId != res.SubId || ovpn.TotalGB != 50 || ovpn.ExpiryTime != 1899999999000 || ovpn.LimitIP != 2 || ovpn.OwnerAdminId != 7 || ovpn.Password != "" || !ovpn.CertOnly {
		t.Fatalf("openvpn row mismatch: %+v", ovpn)
	}
	if got := model.ParseInboundIds(ovpn.InboundIds); len(got) != 2 || !model.InboundIdsContain(got, ovpnDef.Id) || !model.InboundIdsContain(got, second.Id) {
		t.Fatalf("openvpn entitlement mismatch: %v", got)
	}
	var oc model.OpenConnectUser
	if err := db.Where("name = ?", wantName).First(&oc).Error; err != nil {
		t.Fatalf("openconnect row: %v", err)
	}
	if oc.SubId != res.SubId || oc.Password != res.Password {
		t.Fatalf("openconnect row mismatch: %+v", oc)
	}
	if got := model.ParseInboundIds(oc.InboundIds); len(got) != 1 || got[0] != ocDef.Id {
		t.Fatalf("openconnect entitlement mismatch: %v", got)
	}
	var l2tp model.L2TPUser
	if err := db.Where("name = ?", wantName).First(&l2tp).Error; err != nil {
		t.Fatalf("l2tp row: %v", err)
	}
	if got := model.ParseInboundIds(l2tp.InboundIds); len(got) != 2 || !model.InboundIdsContain(got, ikev2Def.Id) || !model.InboundIdsContain(got, l2tpDef.Id) {
		t.Fatalf("ipsec entitlement mismatch: %v", got)
	}
}

// TestClientCreateVpnOnlyZeroXrayInbounds is the user's exact
// scenario: a panel whose inbounds are all VPN-module inbounds. The
// Xray client record is created detached (AllowNoInbounds), then the
// module rows attach to it. Without the flag, the historical
// "at least one inbound is required" rule still applies.
func TestClientCreateVpnOnlyZeroXrayInbounds(t *testing.T) {
	setupBulkDB(t)
	clientSvc := &ClientService{}
	inboundSvc := &InboundService{}

	payload := &ClientCreatePayload{
		Client: model.Client{Email: "vpnonly@x", SubID: "sub-vpn-only", Enable: true},
	}
	if _, err := clientSvc.Create(inboundSvc, payload); err == nil {
		t.Fatal("create with zero inbounds and no flag must still be rejected")
	}
	payload.AllowNoInbounds = true
	if _, err := clientSvc.Create(inboundSvc, payload); err != nil {
		t.Fatalf("VPN-only create: %v", err)
	}
	rec := lookupClientRecord(t, "vpnonly@x")
	if rec.SubID != "sub-vpn-only" || rec.UUID == "" {
		t.Fatalf("detached record mismatch: %+v", rec)
	}
	if ids, err := clientSvc.GetInboundIdsForRecord(rec.Id); err != nil || len(ids) != 0 {
		t.Fatalf("detached record inbound ids = %v, err %v", ids, err)
	}

	ovpnDef, _, _, _ := unifiedDefaults(t)
	svc := &UnifiedClientService{ops: attachStubOps()}
	if _, err := svc.AttachModulesToClient(
		"vpnonly@x", rec.SubID, "", 0, 0, 0,
		selectionOf(model.VpnInboundKindOpenVPN, []int{ovpnDef.Id}), nil, 0,
	); err != nil {
		t.Fatalf("AttachModulesToClient: %v", err)
	}
	if ovpn, _, _ := countModuleRows(t, "vpnonly_x"); ovpn != 1 {
		t.Fatalf("openvpn rows = %d, want 1", ovpn)
	}
}

// TestAttachModulesFailureRollsBackModuleRows: a mid-way module
// failure surfaces a clear error and the unified flow rolls back the
// module rows it created; the Xray client record is not the flow's to
// delete and stays.
func TestAttachModulesFailureRollsBackModuleRows(t *testing.T) {
	setupBulkDB(t)
	clientSvc := &ClientService{}
	if _, err := clientSvc.Create(&InboundService{}, &ClientCreatePayload{
		Client:          model.Client{Email: "partial@x", SubID: "sub-partial", Enable: true},
		AllowNoInbounds: true,
	}); err != nil {
		t.Fatalf("VPN-only create: %v", err)
	}

	ovpnDef, ocDef, _, _ := unifiedDefaults(t)
	ops := attachStubOps()
	ops.createOpenConnect = func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error {
		return errors.New("ocpasswd exploded")
	}
	svc := &UnifiedClientService{ops: ops}
	_, err := svc.AttachModulesToClient(
		"partial@x", "sub-partial", "", 0, 0, 0,
		selectionOf(
			model.VpnInboundKindOpenVPN, []int{ovpnDef.Id},
			model.VpnInboundKindOpenConnect, []int{ocDef.Id},
		), nil, 0)
	if err == nil {
		t.Fatal("expected the module failure to surface")
	}
	if ovpn, oc, l2tp := countModuleRows(t, "partial_x"); ovpn+oc+l2tp != 0 {
		t.Fatalf("rollback violated: leftover rows (ovpn=%d oc=%d l2tp=%d)", ovpn, oc, l2tp)
	}
	// lookupClientRecord fails the test when the row is gone: reaching
	// this line at all proves the Xray record survived the module failure.
	_ = lookupClientRecord(t, "partial@x")
}

// TestGetClientVpnAttachmentsResolution: rows are matched by SubId and
// their entitlements resolve to concrete ids, including the default
// fallback for a row whose stored list is empty.
func TestGetClientVpnAttachmentsResolution(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	ovpnDef, ocDef, ikev2Def, l2tpDef := unifiedDefaults(t)

	if err := db.Create(&model.OpenVPNUser{Name: "legacy", SubId: "sub-resolve", Enable: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.L2TPUser{Name: "legacy", SubId: "sub-resolve", Enable: true,
		InboundIds: model.FormatInboundIds([]int{ikev2Def.Id})}).Error; err != nil {
		t.Fatal(err)
	}

	svc := &UnifiedClientService{ops: attachStubOps()}
	sel, err := svc.GetClientVpnAttachments("sub-resolve", "legacy@x")
	if err != nil {
		t.Fatalf("GetClientVpnAttachments: %v", err)
	}
	if len(sel.OpenVPN) != 1 || sel.OpenVPN[0] != ovpnDef.Id {
		t.Fatalf("openvpn attachments = %v, want the default %d", sel.OpenVPN, ovpnDef.Id)
	}
	if len(sel.OpenConnect) != 0 {
		t.Fatalf("openconnect attachments = %v, want none", sel.OpenConnect)
	}
	if len(sel.IKEv2) != 1 || sel.IKEv2[0] != ikev2Def.Id {
		t.Fatalf("ikev2 attachments = %v", sel.IKEv2)
	}
	// Documented stack semantics: an IKEv2-only row also resolves to
	// the default L2TP inbound (the stored list names nothing of the
	// l2tp kind, so the kind default applies).
	if len(sel.L2TP) != 1 || sel.L2TP[0] != l2tpDef.Id {
		t.Fatalf("l2tp attachments = %v, want the default %d", sel.L2TP, l2tpDef.Id)
	}
	_ = ocDef
}

// TestSyncClientVpnAttachmentsDetachAndUpdate: an emptied kind loses
// its row, a changed kind's entitlement is replaced, and a kind absent
// from the selection is left untouched.
func TestSyncClientVpnAttachmentsDetachAndUpdate(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	ovpnDef, ocDef, _, _ := unifiedDefaults(t)
	second := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "eu-west", Remark: "EU",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
	}
	if err := NewVpnInboundService().CreateInbound(second); err != nil {
		t.Fatalf("CreateInbound(second): %v", err)
	}

	svc := &UnifiedClientService{ops: attachStubOps()}
	if _, err := svc.AttachModulesToClient("sync@x", "sub-sync", "", 0, 0, 0,
		selectionOf(
			model.VpnInboundKindOpenVPN, []int{ovpnDef.Id},
			model.VpnInboundKindOpenConnect, []int{ocDef.Id},
		), nil, 0); err != nil {
		t.Fatalf("AttachModulesToClient: %v", err)
	}

	// OpenVPN: switch entitlement to the second inbound. OpenConnect:
	// not represented in this submission — must stay as it is.
	if err := svc.SyncClientVpnAttachments("sub-sync", "sync@x",
		selectionOf(model.VpnInboundKindOpenVPN, []int{second.Id}), nil, 0, 0, 0, 0); err != nil {
		t.Fatalf("Sync (entitlement change): %v", err)
	}
	var ovpn model.OpenVPNUser
	if err := db.Where("sub_id = ?", "sub-sync").First(&ovpn).Error; err != nil {
		t.Fatalf("openvpn row: %v", err)
	}
	if got := model.ParseInboundIds(ovpn.InboundIds); len(got) != 1 || got[0] != second.Id {
		t.Fatalf("openvpn entitlement after sync = %v, want [%d]", got, second.Id)
	}
	if _, oc, _ := countModuleRows(t, "sync_x"); oc != 1 {
		t.Fatalf("openconnect rows = %d, want 1 (unrepresented kind untouched)", oc)
	}

	// OpenVPN emptied: the row is deleted (access revoked).
	if err := svc.SyncClientVpnAttachments("sub-sync", "sync@x",
		selectionOf(model.VpnInboundKindOpenVPN, []int{}), nil, 0, 0, 0, 0); err != nil {
		t.Fatalf("Sync (detach): %v", err)
	}
	if ovpn, oc, _ := countModuleRows(t, "sync_x"); ovpn != 0 || oc != 1 {
		t.Fatalf("after detach: ovpn=%d oc=%d, want 0/1", ovpn, oc)
	}

	// A selection with no represented kinds changes nothing at all.
	if err := svc.SyncClientVpnAttachments("sub-sync", "sync@x", &ClientVpnInboundSelection{}, nil, 0, 0, 0, 0); err != nil {
		t.Fatalf("Sync (empty selection): %v", err)
	}
	if _, oc, _ := countModuleRows(t, "sync_x"); oc != 1 {
		t.Fatalf("openconnect rows = %d after empty sync, want 1", oc)
	}
}

// TestSyncClientVpnAttachmentsCreatesMissingRow: selecting a kind for
// a client that has no row yet creates it with the shared identity.
func TestSyncClientVpnAttachmentsCreatesMissingRow(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	_, ocDef, _, l2tpDef := unifiedDefaults(t)

	svc := &UnifiedClientService{ops: attachStubOps()}
	const gib = int64(1024 * 1024 * 1024)
	if err := svc.SyncClientVpnAttachments("sub-late", "late@x",
		selectionOf(
			model.VpnInboundKindOpenConnect, []int{ocDef.Id},
			model.VpnInboundKindL2TP, []int{l2tpDef.Id},
		), nil, 10*gib, 0, 1, 3); err != nil {
		t.Fatalf("Sync (create rows): %v", err)
	}
	var oc model.OpenConnectUser
	if err := db.Where("sub_id = ?", "sub-late").First(&oc).Error; err != nil {
		t.Fatalf("openconnect row: %v", err)
	}
	if oc.Name != "late_x" || oc.TotalGB != 10 || oc.LimitIP != 1 || oc.OwnerAdminId != 3 {
		t.Fatalf("openconnect row mismatch: %+v", oc)
	}
	var l2tp model.L2TPUser
	if err := db.Where("sub_id = ?", "sub-late").First(&l2tp).Error; err != nil {
		t.Fatalf("l2tp row: %v", err)
	}
	if got := model.ParseInboundIds(l2tp.InboundIds); len(got) != 1 || got[0] != l2tpDef.Id {
		t.Fatalf("l2tp entitlement = %v, want [%d]", got, l2tpDef.Id)
	}
}

// TestAttachModulesToClientExplicitOpenVPNCredentials: the clients form
// can pin the OpenVPN row's own username/password (collected when a
// selected OpenVPN inbound uses username+password sign-in). The row
// must carry exactly those credentials; the other modules keep the
// shared derived name and shared password.
func TestAttachModulesToClientExplicitOpenVPNCredentials(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	ovpnDef, ocDef, _, _ := unifiedDefaults(t)

	svc := &UnifiedClientService{ops: attachStubOps()}
	creds := &ClientVpnCredentials{OpenVPN: &ModuleCredentials{Username: "vpn_alice", Password: "S3cret!pass"}}
	if _, err := svc.AttachModulesToClient(
		"alice@x", "sub-creds", "sharedpw", 0, 0, 0,
		selectionOf(
			model.VpnInboundKindOpenVPN, []int{ovpnDef.Id},
			model.VpnInboundKindOpenConnect, []int{ocDef.Id},
		), creds, 0); err != nil {
		t.Fatalf("AttachModulesToClient: %v", err)
	}

	var ovpn model.OpenVPNUser
	if err := db.Where("sub_id = ?", "sub-creds").First(&ovpn).Error; err != nil {
		t.Fatalf("openvpn row: %v", err)
	}
	if ovpn.Name != "vpn_alice" || ovpn.Password != "S3cret!pass" {
		t.Fatalf("openvpn row credentials = %q/%q, want vpn_alice/S3cret!pass", ovpn.Name, ovpn.Password)
	}
	var oc model.OpenConnectUser
	if err := db.Where("sub_id = ?", "sub-creds").First(&oc).Error; err != nil {
		t.Fatalf("openconnect row: %v", err)
	}
	if oc.Name != "alice_x" || oc.Password != "sharedpw" {
		t.Fatalf("openconnect row = %q/%q, want alice_x/sharedpw", oc.Name, oc.Password)
	}

	// A second client reusing the same OpenVPN username is rejected by
	// the fail-fast name check.
	if _, err := svc.AttachModulesToClient(
		"bob@x", "sub-creds2", "", 0, 0, 0,
		selectionOf(model.VpnInboundKindOpenVPN, []int{ovpnDef.Id}), creds, 0); err == nil {
		t.Fatal("expected duplicate OpenVPN username to be rejected")
	}
}

// TestSyncClientVpnAttachmentsOpenVPNPasswordChange: on edit the
// OpenVPN username stays fixed (it is the row's identity) while a
// submitted password replaces the stored one.
func TestSyncClientVpnAttachmentsOpenVPNPasswordChange(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	ovpnDef, _, _, _ := unifiedDefaults(t)

	svc := &UnifiedClientService{ops: attachStubOps()}
	creds := &ClientVpnCredentials{OpenVPN: &ModuleCredentials{Username: "vpn_carol", Password: "first-pw"}}
	if _, err := svc.AttachModulesToClient(
		"carol@x", "sub-pw", "", 0, 0, 0,
		selectionOf(model.VpnInboundKindOpenVPN, []int{ovpnDef.Id}), creds, 0); err != nil {
		t.Fatalf("AttachModulesToClient: %v", err)
	}

	edit := &ClientVpnCredentials{OpenVPN: &ModuleCredentials{Username: "renamed", Password: "second-pw"}}
	if err := svc.SyncClientVpnAttachments("sub-pw", "carol@x",
		selectionOf(model.VpnInboundKindOpenVPN, []int{ovpnDef.Id}), edit, 0, 0, 0, 0); err != nil {
		t.Fatalf("Sync (password change): %v", err)
	}
	var ovpn model.OpenVPNUser
	if err := db.Where("sub_id = ?", "sub-pw").First(&ovpn).Error; err != nil {
		t.Fatalf("openvpn row: %v", err)
	}
	if ovpn.Name != "vpn_carol" {
		t.Fatalf("username changed on edit: %q, want vpn_carol (fixed)", ovpn.Name)
	}
	if ovpn.Password != "second-pw" {
		t.Fatalf("password = %q, want second-pw", ovpn.Password)
	}
}
