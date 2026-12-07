package service

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// D1: the legacy Clients list exposed Xray-only zeros for a folded
// identity (his row read up=0/down=0 while /info reported the real
// totals). List() must fold the module counters into the row, exactly
// like the paged list and /info.
func TestListFoldsModuleUsage(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	const subId = "sub-qalist1"
	if err := db.Create(&model.ClientRecord{Email: "qalist1", SubID: subId, Enable: true}).Error; err != nil {
		t.Fatalf("seed record: %v", err)
	}
	if err := db.Create(&xray.ClientTraffic{Email: "qalist1", Up: 0, Down: 0, Enable: true}).Error; err != nil {
		t.Fatalf("seed traffic row: %v", err)
	}
	// The live shape: the OpenVPN row's name is a different username,
	// linked to the identity only by sub_id.
	if err := db.Create(&model.OpenVPNUser{Name: "wqv1", SubId: subId, Scope: model.VpnScopeInbound, Enable: true, Up: 100, Down: 200}).Error; err != nil {
		t.Fatalf("seed ovpn row: %v", err)
	}
	if err := db.Create(&model.L2TPUser{Name: "qalist1", SubId: subId, Enable: true, Up: 50, Down: 70}).Error; err != nil {
		t.Fatalf("seed l2tp row: %v", err)
	}

	// The detail helper agrees with the fold.
	if up, down := NewUnifiedClientService().ModuleUsageForIdentity(subId, "qalist1"); up != 150 || down != 270 {
		t.Fatalf("ModuleUsageForIdentity = %d/%d, want 150/270", up, down)
	}

	rows, err := (&ClientService{}).List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("List returned %d rows, want 1", len(rows))
	}
	tr := rows[0].Traffic
	if tr == nil || tr.Up != 150 || tr.Down != 270 {
		t.Fatalf("List row traffic = %+v, want up=150 down=270", tr)
	}
}

// D3: disabling a client through the panel left its IKEv2 SA and L2TP
// PPP alive and let it dial fresh. BulkSetEnable must flip the module
// rows too — including the OpenVPN row linked only by the record's
// sub_id — and enqueue the module sync that tears the sessions down.
// Re-enable must restore them.
func TestBulkSetEnableFlipsModuleRows(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	const subId = "sub-qadisable1"
	if err := db.Create(&model.ClientRecord{Email: "qadisable1", SubID: subId, Enable: true}).Error; err != nil {
		t.Fatalf("seed record: %v", err)
	}
	if err := db.Create(&model.L2TPUser{Name: "qadisable1", SubId: subId, Enable: true}).Error; err != nil {
		t.Fatalf("seed l2tp row: %v", err)
	}
	if err := db.Create(&model.OpenVPNUser{Name: "wqvdisable", SubId: subId, Scope: model.VpnScopeInbound, Enable: true}).Error; err != nil {
		t.Fatalf("seed ovpn row: %v", err)
	}

	res, _, err := (&ClientService{}).BulkSetEnable(nil, []string{"qadisable1"}, false)
	if err != nil {
		t.Fatalf("BulkSetEnable(false): %v", err)
	}
	if res.Changed != 1 {
		t.Fatalf("BulkSetEnable changed = %d, want 1 (skipped: %+v)", res.Changed, res.Skipped)
	}
	var l2tp model.L2TPUser
	if err := db.Where("name = ?", "qadisable1").First(&l2tp).Error; err != nil || l2tp.Enable {
		t.Fatalf("L2TP row after disable = %+v (err %v), want enable=false", l2tp, err)
	}
	var ovpn model.OpenVPNUser
	if err := db.Where("name = ?", "wqvdisable").First(&ovpn).Error; err != nil || ovpn.Enable {
		t.Fatalf("OpenVPN row after disable = %+v (err %v), want enable=false", ovpn, err)
	}
	var tasks int64
	if err := db.Model(&model.VpnSyncTask{}).Count(&tasks).Error; err != nil || tasks == 0 {
		t.Fatalf("sync tasks after disable = %d (err %v), want > 0 (the teardown is queued)", tasks, err)
	}

	res, _, err = (&ClientService{}).BulkSetEnable(nil, []string{"qadisable1"}, true)
	if err != nil {
		t.Fatalf("BulkSetEnable(true): %v", err)
	}
	if res.Changed != 1 {
		t.Fatalf("BulkSetEnable(true) changed = %d, want 1", res.Changed)
	}
	if err := db.Where("name = ?", "qadisable1").First(&l2tp).Error; err != nil || !l2tp.Enable {
		t.Fatalf("L2TP row after re-enable = %+v (err %v), want enable=true", l2tp, err)
	}
	if err := db.Where("name = ?", "wqvdisable").First(&ovpn).Error; err != nil || !ovpn.Enable {
		t.Fatalf("OpenVPN row after re-enable = %+v (err %v), want enable=true", ovpn, err)
	}
}

// D3 (companion): an Xray-only client has no module rows, so the
// module flip is a no-op, not an error.
func TestSetModuleIdentityEnableNoModuleRowsIsNoop(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	if err := db.Create(&model.ClientRecord{Email: "xrayonly", SubID: "sub-xrayonly", Enable: true}).Error; err != nil {
		t.Fatalf("seed record: %v", err)
	}
	changed, err := NewUnifiedClientService().SetModuleIdentityEnable("xrayonly", false)
	if err != nil {
		t.Fatalf("SetModuleIdentityEnable = (%d, %v), want (0, nil)", changed, err)
	}
	if changed != 0 {
		t.Fatalf("SetModuleIdentityEnable changed = %d, want 0", changed)
	}
}
