package controller

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/entity"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// TestUpdateHandlerSingleToggleFlipsModuleRows pins the matrix FAIL:
// the Clients-page toggle (useClients.ts setEnable) sends full client
// fields but NO vpnInboundIds, so update() left the VPN module rows
// untouched and a "disabled" client kept its IKEv2 SA / L2TP PPP
// alive. Flipping enable must flip the module rows too (the same
// SetModuleIdentityEnable the bulk path uses), and re-enabling must
// restore them. The toggle payload carries no vpnInboundIds on purpose.
func TestUpdateHandlerSingleToggleFlipsModuleRows(t *testing.T) {
	const email = "single-toggle@example.com"
	const subId = "sub-single-toggle"
	dbDir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", dbDir)
	dbtest.InitDB(t, filepath.Join(dbDir, "x-ui.db"))
	db := database.GetDB()

	ib := &model.Inbound{
		UserId: 1, Enable: true, Port: 43350, Tag: "in-single-toggle",
		Protocol: model.VLESS, Settings: `{"clients": []}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(ib).Error; err != nil {
		t.Fatalf("create inbound: %v", err)
	}
	if _, err := (&service.ClientService{}).Create(&service.InboundService{}, &service.ClientCreatePayload{
		Client:     model.Client{Email: email, ID: "11111111-2222-3333-4444-555555555555", SubID: subId, Enable: true},
		InboundIds: []int{ib.Id},
	}); err != nil {
		t.Fatalf("seed client: %v", err)
	}
	// The live shape: the L2TP row shares the identity's name, the
	// OpenVPN row is linked only by sub_id.
	if err := db.Create(&model.L2TPUser{Name: email, SubId: subId, Enable: true}).Error; err != nil {
		t.Fatalf("seed l2tp row: %v", err)
	}
	if err := db.Create(&model.OpenVPNUser{Name: "wqvstoggle", SubId: subId, Scope: model.VpnScopeInbound, Enable: true}).Error; err != nil {
		t.Fatalf("seed ovpn row: %v", err)
	}

	a := &ClientController{}
	a.unifiedService = service.NewUnifiedClientService()

	toggle := func(enable bool) {
		t.Helper()
		c, w := postCtx(t, email, map[string]any{
			"email": email, "id": "11111111-2222-3333-4444-555555555555",
			"subId": subId, "enable": enable,
			"totalGB": 0, "expiryTime": 0, "limitIp": 0, "limitHwid": 0,
		})
		a.update(c)
		var msg entity.Msg
		if err := json.Unmarshal(w.Body.Bytes(), &msg); err != nil {
			t.Fatalf("decode response %q: %v", w.Body.String(), err)
		}
		if !msg.Success {
			t.Fatalf("toggle enable=%v: response success=false: %q", enable, w.Body.String())
		}
	}
	assertModuleRows := func(want bool) {
		t.Helper()
		var l2tp model.L2TPUser
		if err := db.Where("name = ?", email).First(&l2tp).Error; err != nil || l2tp.Enable != want {
			t.Fatalf("L2TP row after toggle = %+v (err %v), want enable=%v", l2tp, err, want)
		}
		var ovpn model.OpenVPNUser
		if err := db.Where("name = ?", "wqvstoggle").First(&ovpn).Error; err != nil || ovpn.Enable != want {
			t.Fatalf("OpenVPN row after toggle = %+v (err %v), want enable=%v", ovpn, err, want)
		}
	}

	toggle(false)
	assertModuleRows(false)
	var tasks int64
	if err := db.Model(&model.VpnSyncTask{}).Count(&tasks).Error; err != nil || tasks == 0 {
		t.Fatalf("sync tasks after disable = %d (err %v), want > 0 (the teardown is queued)", tasks, err)
	}

	toggle(true)
	assertModuleRows(true)
}
