package service

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// recordingDeleteOps wraps the unified stub operations so a test can
// see exactly which module delete paths the cascade invoked, while the
// stubs still perform the DB-level row removal the real paths end in.
func recordingDeleteOps() (unifiedModuleOps, *[]string) {
	ops := unifiedStubOps()
	calls := &[]string{}
	wrap := func(kind string, fn func(string) error) func(string) error {
		return func(name string) error {
			*calls = append(*calls, kind+":"+name)
			return fn(name)
		}
	}
	ops.deleteOpenVPN = wrap("openvpn", ops.deleteOpenVPN)
	ops.deleteOpenConnect = wrap("openconnect", ops.deleteOpenConnect)
	ops.deleteIPSec = wrap("ipsec", ops.deleteIPSec)
	return ops, calls
}

func countModuleRowByName(t *testing.T, m any, name string) int64 {
	t.Helper()
	var n int64
	if err := database.GetDB().Model(m).Where("name = ?", name).Count(&n).Error; err != nil {
		t.Fatalf("count rows for %q: %v", name, err)
	}
	return n
}

// TestDeleteClientVpnAttachmentsAllModules: the cascade resolves the
// client's rows in all three modules through the identity rule's three
// match routes (shared sub_id, the row's email field, the derived
// module name) and removes each through the module's delete path,
// leaving unrelated customers' rows alone.
func TestDeleteClientVpnAttachmentsAllModules(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	const email = "bob@example.com"
	const subId = "subid00000000002"
	name := ModuleClientName(email, subId)

	seed := []any{
		// Matched by the shared sub_id.
		&model.OpenVPNUser{Name: name, Password: "x", Enable: true, SubId: subId},
		// Matched by the row's email field alone.
		&model.OpenConnectUser{Name: "oc_other", Password: "x", Enable: true, SubId: "unrelatedsub0001", Email: email},
		// Matched by the derived module name alone.
		&model.L2TPUser{Name: name, Password: "x", Enable: true, SubId: "unrelatedsub0002"},
		// Another customer's row: must survive.
		&model.OpenVPNUser{Name: "mallory", Password: "x", Enable: true, SubId: "unrelatedsub0003", Email: "mallory@x"},
	}
	for _, row := range seed {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}

	ops, calls := recordingDeleteOps()
	svc := &UnifiedClientService{ops: ops}
	if err := svc.DeleteClientVpnAttachments(subId, email); err != nil {
		t.Fatalf("DeleteClientVpnAttachments: %v", err)
	}

	want := map[string]bool{
		"openvpn:" + name:      false,
		"openconnect:oc_other": false,
		"ipsec:" + name:        false,
	}
	for _, call := range *calls {
		if _, ok := want[call]; ok {
			want[call] = true
		}
	}
	for call, seen := range want {
		if !seen {
			t.Fatalf("module delete path %q was not invoked; calls: %v", call, *calls)
		}
	}
	if n := countModuleRowByName(t, &model.OpenVPNUser{}, name); n != 0 {
		t.Fatalf("openvpn row survived cascade (%d)", n)
	}
	if n := countModuleRowByName(t, &model.OpenConnectUser{}, "oc_other"); n != 0 {
		t.Fatalf("openconnect row survived cascade (%d)", n)
	}
	if n := countModuleRowByName(t, &model.L2TPUser{}, name); n != 0 {
		t.Fatalf("l2tp row survived cascade (%d)", n)
	}
	if n := countModuleRowByName(t, &model.OpenVPNUser{}, "mallory"); n != 1 {
		t.Fatalf("unrelated customer's row was removed (%d left)", n)
	}
}

// TestDeleteClientVpnAttachmentsNoRows: a client without module rows
// cascades to nothing — no delete path is invoked and no error comes
// back, so plain Xray clients delete exactly as before.
func TestDeleteClientVpnAttachmentsNoRows(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	ops, calls := recordingDeleteOps()
	svc := &UnifiedClientService{ops: ops}
	if err := svc.DeleteClientVpnAttachments("subid00000000009", "nobody@x"); err != nil {
		t.Fatalf("DeleteClientVpnAttachments: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("delete paths invoked for a client without module rows: %v", *calls)
	}
}

// TestDeleteClientVpnAttachmentsFailureSurfaces: one module's delete
// failure is returned (naming the module) while the other modules'
// rows are still removed — the caller can report a partial success
// instead of the failure silently orphaning every row.
func TestDeleteClientVpnAttachmentsFailureSurfaces(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	const email = "carol@x"
	const subId = "subid00000000003"
	name := ModuleClientName(email, subId)
	for _, row := range []any{
		&model.OpenVPNUser{Name: name, Password: "x", Enable: true, SubId: subId},
		&model.OpenConnectUser{Name: name, Password: "x", Enable: true, SubId: subId},
		&model.L2TPUser{Name: name, Password: "x", Enable: true, SubId: subId},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}

	ops, _ := recordingDeleteOps()
	ops.deleteOpenConnect = func(string) error { return errors.New("ocpasswd exploded") }
	svc := &UnifiedClientService{ops: ops}
	err := svc.DeleteClientVpnAttachments(subId, email)
	if err == nil || !strings.Contains(err.Error(), "OpenConnect") || !strings.Contains(err.Error(), "ocpasswd exploded") {
		t.Fatalf("cascade error = %v, want it to name OpenConnect and the cause", err)
	}
	if n := countModuleRowByName(t, &model.OpenVPNUser{}, name); n != 0 {
		t.Fatalf("openvpn row survived despite the OpenConnect failure (%d)", n)
	}
	if n := countModuleRowByName(t, &model.L2TPUser{}, name); n != 0 {
		t.Fatalf("l2tp row survived despite the OpenConnect failure (%d)", n)
	}
	if n := countModuleRowByName(t, &model.OpenConnectUser{}, name); n != 1 {
		t.Fatalf("openconnect row should remain after its delete failed (%d left)", n)
	}
}

// TestBulkDeleteCascadesVpnAttachments: BulkDelete (the funnel for the
// bulk-delete, delDepleted, inbound-delete and admin-delete paths)
// cascades into the modules for every record it actually deleted.
func TestBulkDeleteCascadesVpnAttachments(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()
	inboundSvc := &InboundService{}

	email := "cascade@x"
	c := model.Client{Email: email, ID: "22222222-2222-2222-2222-222222222222", SubID: "cascadesub000001", Enable: true}
	ib := mkInbound(t, 52050, model.VLESS, clientsSettings(t, []model.Client{c}))
	svc := &ClientService{}
	if err := svc.SyncInbound(nil, ib.Id, []model.Client{c}); err != nil {
		t.Fatalf("seed linkage: %v", err)
	}
	name := ModuleClientName(email, c.SubID)
	for _, row := range []any{
		&model.OpenVPNUser{Name: name, Password: "x", Enable: true, SubId: c.SubID},
		&model.L2TPUser{Name: name, Password: "x", Enable: true, SubId: c.SubID},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}

	ops, _ := recordingDeleteOps()
	unified := &UnifiedClientService{ops: ops}
	var gotSubId, gotEmail string
	svc.deleteVpnAttachments = func(subId, em string) error {
		gotSubId, gotEmail = subId, em
		return unified.DeleteClientVpnAttachments(subId, em)
	}

	result, _, err := svc.BulkDelete(inboundSvc, []string{email}, false)
	if err != nil {
		t.Fatalf("BulkDelete: %v", err)
	}
	if result.Deleted != 1 {
		t.Fatalf("deleted = %d, want 1 (result %+v)", result.Deleted, result)
	}
	if len(result.VpnCleanupErrors) != 0 {
		t.Fatalf("unexpected VPN cleanup errors: %+v", result.VpnCleanupErrors)
	}
	if gotSubId != c.SubID || gotEmail != email {
		t.Fatalf("cascade identity = (%q, %q), want (%q, %q)", gotSubId, gotEmail, c.SubID, email)
	}
	if n := countModuleRowByName(t, &model.OpenVPNUser{}, name); n != 0 {
		t.Fatalf("openvpn row survived BulkDelete (%d)", n)
	}
	if n := countModuleRowByName(t, &model.L2TPUser{}, name); n != 0 {
		t.Fatalf("l2tp row survived BulkDelete (%d)", n)
	}
}

// TestBulkDeleteVpnCascadeFailureIsReported: the record deletion
// stands when the cascade fails, and the failure is surfaced on the
// result instead of silently orphaning the module rows.
func TestBulkDeleteVpnCascadeFailureIsReported(t *testing.T) {
	setupBulkDB(t)
	inboundSvc := &InboundService{}

	email := "cascadefail@x"
	c := model.Client{Email: email, ID: "33333333-3333-3333-3333-333333333333", SubID: "cascadefail00001", Enable: true}
	ib := mkInbound(t, 52051, model.VLESS, clientsSettings(t, []model.Client{c}))
	svc := &ClientService{}
	if err := svc.SyncInbound(nil, ib.Id, []model.Client{c}); err != nil {
		t.Fatalf("seed linkage: %v", err)
	}
	svc.deleteVpnAttachments = func(string, string) error { return errors.New("daemon unreachable") }

	result, _, err := svc.BulkDelete(inboundSvc, []string{email}, false)
	if err != nil {
		t.Fatalf("BulkDelete: %v", err)
	}
	if result.Deleted != 1 {
		t.Fatalf("deleted = %d, want 1 — the record deletion must stand", result.Deleted)
	}
	if _, err := svc.GetRecordByEmail(nil, email); err == nil {
		t.Fatalf("client record should be gone despite the cascade failure")
	}
	if len(result.VpnCleanupErrors) != 1 || result.VpnCleanupErrors[0].Email != email ||
		!strings.Contains(result.VpnCleanupErrors[0].Reason, "daemon unreachable") {
		t.Fatalf("vpnCleanupErrors = %+v, want one entry for %s naming the cause", result.VpnCleanupErrors, email)
	}
}

// TestDetachByEmailKeepsVpnAttachments: detaching a client from an
// inbound is NOT a record deletion — the module rows belong to the
// surviving record and must not be cascaded away.
func TestDetachByEmailKeepsVpnAttachments(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()
	inboundSvc := &InboundService{}

	email := "detach@x"
	c := model.Client{Email: email, ID: "44444444-4444-4444-4444-444444444444", SubID: "detachsub0000001", Enable: true}
	ib := mkInbound(t, 52052, model.VLESS, clientsSettings(t, []model.Client{c}))
	svc := &ClientService{}
	if err := svc.SyncInbound(nil, ib.Id, []model.Client{c}); err != nil {
		t.Fatalf("seed linkage: %v", err)
	}
	name := ModuleClientName(email, c.SubID)
	if err := db.Create(&model.OpenVPNUser{Name: name, Password: "x", Enable: true, SubId: c.SubID}).Error; err != nil {
		t.Fatalf("seed module row: %v", err)
	}

	if _, err := svc.DetachByEmail(inboundSvc, ib.Id, email); err != nil {
		t.Fatalf("DetachByEmail: %v", err)
	}
	if _, err := svc.GetRecordByEmail(nil, email); err != nil {
		t.Fatalf("client record must survive a detach: %v", err)
	}
	if n := countModuleRowByName(t, &model.OpenVPNUser{}, name); n != 1 {
		t.Fatalf("detach removed the client's module row (%d left)", n)
	}
}

// TestDeleteOrphansCascadesVpnAttachments: an unattached record — a
// VPN-only client is exactly that — still owns module rows, and
// DeleteOrphans must cascade them away with the record.
func TestDeleteOrphansCascadesVpnAttachments(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()

	if err := db.Create(&model.ClientRecord{Email: "orphan@x", SubID: "orphansub0000001", Enable: true}).Error; err != nil {
		t.Fatalf("seed orphan record: %v", err)
	}
	var gotSubId, gotEmail string
	svc := &ClientService{deleteVpnAttachments: func(subId, em string) error {
		gotSubId, gotEmail = subId, em
		return nil
	}}

	deleted, err := svc.DeleteOrphans()
	if err != nil {
		t.Fatalf("DeleteOrphans: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}
	if gotSubId != "orphansub0000001" || gotEmail != "orphan@x" {
		t.Fatalf("cascade identity = (%q, %q), want the orphan's", gotSubId, gotEmail)
	}
}
