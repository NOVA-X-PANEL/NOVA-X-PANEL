package service

import (
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

func seedModuleRowL2TP(t *testing.T, name, subId string, up, down int64) {
	t.Helper()
	row := model.L2TPUser{Name: name, SubId: subId, Enable: true, Up: up, Down: down}
	if err := database.GetDB().Create(&row).Error; err != nil {
		t.Fatalf("create l2tp row %s: %v", name, err)
	}
}

func seedModuleRowOpenVPN(t *testing.T, name, subId string, up, down int64) {
	t.Helper()
	row := model.OpenVPNUser{Name: name, SubId: subId, Enable: true, Up: up, Down: down}
	if err := database.GetDB().Create(&row).Error; err != nil {
		t.Fatalf("create openvpn row %s: %v", name, err)
	}
}

func moduleRowUsage(t *testing.T, table, name string) (int64, int64) {
	t.Helper()
	db := database.GetDB()
	switch table {
	case "l2tp":
		var row model.L2TPUser
		if err := db.Where("name = ?", name).First(&row).Error; err != nil {
			t.Fatalf("load l2tp row %s: %v", name, err)
		}
		return row.Up, row.Down
	case "openvpn":
		var row model.OpenVPNUser
		if err := db.Where("name = ?", name).First(&row).Error; err != nil {
			t.Fatalf("load openvpn row %s: %v", name, err)
		}
		return row.Up, row.Down
	default:
		t.Fatalf("unknown module table %s", table)
		return 0, 0
	}
}

// Bug 1: a record-backed identity's reset must zero the module rows too,
// not just the Xray client_traffics row — the displayed total is the fold
// of Xray + module counters, so zeroing Xray alone left the row visibly
// unchanged. The OpenVPN row below is named with the DERIVED module name
// (SanitizeOpenVPNClientName), which only the (subId, email) resolver
// reaches — an email-only lookup would miss it.
func TestResetTrafficByEmail_ZeroesModuleRows(t *testing.T) {
	setupBulkDB(t)
	svc := &ClientService{}
	inboundSvc := &InboundService{}

	email := "reset-mod@x"
	subId := "sub-reset-1"
	c := model.Client{Email: email, ID: "11111111-1111-1111-1111-111111111111", SubID: subId, Enable: true}
	ib := mkInbound(t, 53011, model.VLESS, clientsSettings(t, []model.Client{c}))
	if err := svc.SyncInbound(nil, ib.Id, []model.Client{c}); err != nil {
		t.Fatalf("seed linkage: %v", err)
	}
	mkTraffic(t, ib.Id, email, 10, 20, 0, 0, true)
	seedModuleRowL2TP(t, email, subId, 100, 200)
	derived := ModuleClientName(email, subId)
	seedModuleRowOpenVPN(t, derived, subId, 300, 400)
	// A per-inbound baseline for the L2TP user must follow the reset.
	if err := database.GetDB().Create(&model.VpnInboundTrafficBaseline{
		InboundId: 999, UserKind: "l2tp", UserName: email, Up: 50, Down: 60,
	}).Error; err != nil {
		t.Fatalf("create baseline: %v", err)
	}

	if _, err := svc.ResetTrafficByEmail(inboundSvc, email); err != nil {
		t.Fatalf("ResetTrafficByEmail: %v", err)
	}

	tr := trafficOf(t, email)
	if tr.Up != 0 || tr.Down != 0 {
		t.Fatalf("xray: expected up/down 0, got up=%d down=%d", tr.Up, tr.Down)
	}
	if up, down := moduleRowUsage(t, "l2tp", email); up != 0 || down != 0 {
		t.Fatalf("l2tp: expected up/down 0, got up=%d down=%d", up, down)
	}
	if up, down := moduleRowUsage(t, "openvpn", derived); up != 0 || down != 0 {
		t.Fatalf("openvpn (derived name %s): expected up/down 0, got up=%d down=%d", derived, up, down)
	}
	var n int64
	_ = database.GetDB().Model(&model.VpnInboundTrafficBaseline{}).
		Where("user_kind = ? AND user_name = ?", "l2tp", email).Count(&n)
	if n != 0 {
		t.Fatalf("baseline: expected the l2tp baseline rows to be dropped, %d remain", n)
	}
}

// Bug 1, bulk path: the same module zeroing must happen for every record
// in a bulk reset.
func TestBulkResetTraffic_ZeroesModuleRows(t *testing.T) {
	setupBulkDB(t)
	svc := &ClientService{}
	inboundSvc := &InboundService{}

	seed := func(email, subId string, port int) {
		c := model.Client{Email: email, ID: "11111111-1111-1111-1111-111111111111", SubID: subId, Enable: true}
		ib := mkInbound(t, port, model.VLESS, clientsSettings(t, []model.Client{c}))
		if err := svc.SyncInbound(nil, ib.Id, []model.Client{c}); err != nil {
			t.Fatalf("seed linkage %s: %v", email, err)
		}
		mkTraffic(t, ib.Id, email, 10, 20, 0, 0, true)
		seedModuleRowL2TP(t, email, subId, 100, 200)
	}
	seed("bulk-mod-a@x", "sub-bulk-a", 53012)
	seed("bulk-mod-b@x", "sub-bulk-b", 53013)

	if _, err := svc.BulkResetTraffic(inboundSvc, []string{"bulk-mod-a@x", "bulk-mod-b@x"}); err != nil {
		t.Fatalf("BulkResetTraffic: %v", err)
	}

	for _, email := range []string{"bulk-mod-a@x", "bulk-mod-b@x"} {
		tr := trafficOf(t, email)
		if tr.Up != 0 || tr.Down != 0 {
			t.Fatalf("%s xray: expected up/down 0, got up=%d down=%d", email, tr.Up, tr.Down)
		}
		if up, down := moduleRowUsage(t, "l2tp", email); up != 0 || down != 0 {
			t.Fatalf("%s l2tp: expected up/down 0, got up=%d down=%d", email, up, down)
		}
	}
}

// Bug 1, reset-all path: the global reset must zero every module row,
// including a module-only identity with no Xray row at all.
func TestResetAllTraffics_ZeroesModuleRows(t *testing.T) {
	setupBulkDB(t)
	svc := &ClientService{}

	seedModuleRowL2TP(t, "mod-only@x", "sub-mod-only", 100, 200)
	seedModuleRowOpenVPN(t, "mod-only-ovpn", "sub-mod-only", 300, 400)

	if _, err := svc.ResetAllTraffics(); err != nil {
		t.Fatalf("ResetAllTraffics: %v", err)
	}

	if up, down := moduleRowUsage(t, "l2tp", "mod-only@x"); up != 0 || down != 0 {
		t.Fatalf("l2tp module-only: expected up/down 0, got up=%d down=%d", up, down)
	}
	if up, down := moduleRowUsage(t, "openvpn", "mod-only-ovpn"); up != 0 || down != 0 {
		t.Fatalf("openvpn module-only: expected up/down 0, got up=%d down=%d", up, down)
	}
}

// Bug 2: the websocket client-stats broadcast must carry the folded
// (Xray + module) totals, like the REST clients list does — Xray-only
// rows made the Clients page's live merge overwrite the folded totals
// with zeros, so usage visibly dropped to 0 every 5s and came back on
// the next REST refetch. A shared-subId identity must fold onto at most
// one broadcast row.
func TestFoldModuleUsageIntoClientTraffics(t *testing.T) {
	setupBulkDB(t)
	db := database.GetDB()

	mkRecord := func(email, subId string) {
		rec := &model.ClientRecord{
			Email: email, UUID: "11111111-1111-1111-1111-111111111111",
			SubID: subId, Enable: true,
		}
		if err := db.Create(rec).Error; err != nil {
			t.Fatalf("create record %s: %v", email, err)
		}
	}
	mkRecord("fold-a@x", "sub-fold")
	mkRecord("fold-b@x", "sub-fold")
	mkRecord("fold-c@x", "sub-fold-c")

	seedModuleRowL2TP(t, "fold-a@x", "sub-fold", 100, 200)
	seedModuleRowOpenVPN(t, "fold-a@x", "sub-fold", 300, 400)
	seedModuleRowL2TP(t, "fold-c@x", "sub-fold-c", 1000, 2000)

	stats := []*xray.ClientTraffic{
		{Email: "fold-a@x", Up: 10, Down: 20},
		{Email: "fold-b@x", Up: 5, Down: 6},
		{Email: "fold-c@x", Up: 7, Down: 8},
		{Email: "plain@x", Up: 1, Down: 2},
	}
	NewUnifiedClientService().FoldModuleUsageIntoClientTraffics(stats)

	// fold-a carries the whole shared-subId identity (100+300, 200+400).
	if stats[0].Up != 410 || stats[0].Down != 620 {
		t.Fatalf("fold-a: expected up/down 410/620, got up=%d down=%d", stats[0].Up, stats[0].Down)
	}
	// fold-b shares the subId: the identity must NOT fold twice.
	if stats[1].Up != 5 || stats[1].Down != 6 {
		t.Fatalf("fold-b: expected untouched up/down 5/6, got up=%d down=%d", stats[1].Up, stats[1].Down)
	}
	if stats[2].Up != 1007 || stats[2].Down != 2008 {
		t.Fatalf("fold-c: expected up/down 1007/2008, got up=%d down=%d", stats[2].Up, stats[2].Down)
	}
	if stats[3].Up != 1 || stats[3].Down != 2 {
		t.Fatalf("plain: expected untouched up/down 1/2, got up=%d down=%d", stats[3].Up, stats[3].Down)
	}
}
