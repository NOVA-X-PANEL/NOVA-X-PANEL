package service

import (
	"slices"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// seedFoldedIdentity writes one Xray client record plus an inbound-scope
// OpenVPN user folded onto the same subscription identity. The Xray side
// carries xrayUp/xrayDown bytes; the OpenVPN row carries the rest. It
// returns the record.
func seedFoldedIdentity(t *testing.T, email, subId, ovpnName string, xrayUp, xrayDown int64, ovpnUp, ovpnDown int64, totalGB int64) model.ClientRecord {
	t.Helper()
	db := database.GetDB()
	now := time.Now().UnixMilli()
	rec := model.ClientRecord{
		Email: email, SubID: subId, Enable: true,
		TotalGB: totalGB, ExpiryTime: now + 30*pagingDay,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.Create(&rec).Error; err != nil {
		t.Fatalf("create record %s: %v", email, err)
	}
	if err := db.Create(&xray.ClientTraffic{
		Email: email, Enable: true, Up: xrayUp, Down: xrayDown,
		Total: totalGB, ExpiryTime: rec.ExpiryTime,
	}).Error; err != nil {
		t.Fatalf("create traffic %s: %v", email, err)
	}
	if err := db.Create(&model.OpenVPNUser{
		Name: ovpnName, Password: "pw", Enable: true,
		TotalGB: totalGB / pagingGB, SubId: subId,
		Up: ovpnUp, Down: ovpnDown,
	}).Error; err != nil {
		t.Fatalf("create openvpn user %s: %v", ovpnName, err)
	}
	return rec
}

func findRow(items []ClientSlim, email string) *ClientSlim {
	for i := range items {
		if items[i].Email == email {
			return &items[i]
		}
	}
	return nil
}

// TestListPagedFoldedRecordIncludesOpenVPNUsage is the defect #2 repro:
// an identity whose traffic is (mostly) OpenVPN must show the combined
// counters on its Clients-list row, exactly like the subscription fold
// (sub foldModuleUsage) reports them. On the base code the row carried
// only the Xray counters.
func TestListPagedFoldedRecordIncludesOpenVPNUsage(t *testing.T) {
	svc, inboundSvc, settingSvc := setupPagingServices(t)

	seedFoldedIdentity(t, "folded@x", "sub-folded", "folded_ovpn",
		100, 200, 3000, 4000, 10*pagingGB)

	resp, err := svc.ListPaged(inboundSvc, settingSvc, ClientPageParams{Page: 1, PageSize: 25}, allClientScope())
	if err != nil {
		t.Fatalf("ListPaged: %v", err)
	}
	row := findRow(resp.Items, "folded@x")
	if row == nil {
		t.Fatalf("folded record row missing from list: %+v", resp.Items)
	}
	if row.Traffic == nil {
		t.Fatalf("folded row has no traffic payload")
	}
	if row.Traffic.Up != 3100 || row.Traffic.Down != 4200 {
		t.Fatalf("folded row traffic = up %d / down %d, want 3100 / 4200 (Xray 100/200 + OpenVPN 3000/4000)",
			row.Traffic.Up, row.Traffic.Down)
	}
}

// TestListPagedFoldedRecordDepletedByOpenVPNUsage: the summary buckets
// must judge a folded record by its combined usage too — a client over
// quota through OpenVPN alone is depleted, not active.
func TestListPagedFoldedRecordDepletedByOpenVPNUsage(t *testing.T) {
	svc, inboundSvc, settingSvc := setupPagingServices(t)

	// 1 GiB plan, zero Xray usage, 2 GiB of OpenVPN usage.
	seedFoldedIdentity(t, "over@x", "sub-over", "over_ovpn",
		0, 0, pagingGB, pagingGB, pagingGB)

	resp, err := svc.ListPaged(inboundSvc, settingSvc, ClientPageParams{Page: 1, PageSize: 25}, allClientScope())
	if err != nil {
		t.Fatalf("ListPaged: %v", err)
	}
	if resp.Summary.DepletedCount != 1 || resp.Summary.Active != 0 {
		t.Fatalf("summary depleted/active = %d/%d, want 1/0 (OpenVPN usage alone exceeds the plan)",
			resp.Summary.DepletedCount, resp.Summary.Active)
	}
	if !slices.Contains(resp.Summary.Depleted, "over@x") {
		t.Fatalf("summary depleted list = %v, want it to contain over@x", resp.Summary.Depleted)
	}
	row := findRow(resp.Items, "over@x")
	if row == nil || row.Traffic == nil || row.Traffic.Up+row.Traffic.Down != 2*pagingGB {
		t.Fatalf("row = %+v, want combined traffic of 2 GiB", row)
	}
}

// TestListPagedOpenVPNOnline is the defect #3 repro: a client connected
// through OpenVPN (a live row in open_vpn_sessions) must read as online
// in the Clients list — for a folded record row and for a module-only
// row alike. On the base code the online set came from the Xray process
// alone, so both read offline.
func TestListPagedOpenVPNOnline(t *testing.T) {
	svc, inboundSvc, settingSvc := setupPagingServices(t)
	db := database.GetDB()

	seedFoldedIdentity(t, "online@x", "sub-online", "online_ovpn",
		0, 0, 10, 10, 10*pagingGB)
	if err := db.Create(&model.OpenVPNUser{
		Name: "solo_ovpn", Password: "pw", Enable: true, TotalGB: 5,
		SubId: "sub-solo", Up: 5, Down: 5,
	}).Error; err != nil {
		t.Fatalf("create module-only user: %v", err)
	}
	for _, name := range []string{"online_ovpn", "solo_ovpn"} {
		if err := db.Create(&model.OpenVPNSession{
			Name: name, RealIp: "203.0.113.7", RealPort: "51111",
			ConnectedAt: time.Now().UnixMilli(), UpdatedAt: time.Now().UnixMilli(),
		}).Error; err != nil {
			t.Fatalf("create session %s: %v", name, err)
		}
	}

	resp, err := svc.ListPaged(inboundSvc, settingSvc, ClientPageParams{Page: 1, PageSize: 25}, allClientScope())
	if err != nil {
		t.Fatalf("ListPaged: %v", err)
	}
	if resp.Summary.OnlineCount != 2 {
		t.Fatalf("summary onlineCount = %d, want 2 (folded record + module-only row)", resp.Summary.OnlineCount)
	}
	if !slices.Contains(resp.Summary.Online, "online@x") {
		t.Fatalf("summary online = %v, want the folded record email online@x", resp.Summary.Online)
	}
	if !slices.Contains(resp.Summary.Online, "solo_ovpn") {
		t.Fatalf("summary online = %v, want the module-only key solo_ovpn", resp.Summary.Online)
	}

	// The "online" bucket filter must find both rows as well.
	resp2, err := svc.ListPaged(inboundSvc, settingSvc, ClientPageParams{Page: 1, PageSize: 25, Filter: "online"}, allClientScope())
	if err != nil {
		t.Fatalf("ListPaged (online filter): %v", err)
	}
	if findRow(resp2.Items, "online@x") == nil || findRow(resp2.Items, "solo_ovpn") == nil {
		t.Fatalf("online filter items = %v, want both OpenVPN-connected rows", pagedEmails(resp2.Items))
	}

	// The flat online key list behind GET /clients/onlines resolves the
	// same identities.
	keys := ModuleOnlineRowKeys()
	if !slices.Contains(keys, "online@x") || !slices.Contains(keys, "solo_ovpn") {
		t.Fatalf("ModuleOnlineRowKeys = %v, want online@x and solo_ovpn", keys)
	}
}

func TestListPagedOpenConnectOnline(t *testing.T) {
	svc, inboundSvc, settingSvc := setupPagingServices(t)
	db := database.GetDB()
	for _, state := range []struct {
		name  string
		ended bool
	}{
		{name: "active_oc"},
		{name: "ended_oc", ended: true},
	} {
		if err := db.Create(&model.OpenConnectUser{Name: state.name, Password: "pw", Enable: true}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.OpenConnectSession{Name: state.name, Ended: state.ended}).Error; err != nil {
			t.Fatal(err)
		}
	}
	resp, err := svc.ListPaged(inboundSvc, settingSvc, ClientPageParams{Page: 1, PageSize: 25, Filter: "online"}, allClientScope())
	if err != nil {
		t.Fatal(err)
	}
	if findRow(resp.Items, "active_oc") == nil || findRow(resp.Items, "ended_oc") != nil {
		t.Fatalf("online filter items = %v, want only the active OpenConnect row", pagedEmails(resp.Items))
	}
	keys := ModuleOnlineRowKeys()
	if !slices.Contains(keys, "active_oc") || slices.Contains(keys, "ended_oc") {
		t.Fatalf("ModuleOnlineRowKeys = %v, want only the active OpenConnect key", keys)
	}
}
