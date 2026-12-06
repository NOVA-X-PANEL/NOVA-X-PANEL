package sub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// Defect #4 regression: a VPN-only identity whose module row is linked
// ONLY by its derived module name showed "Inactive" on the subscription
// page and enabled=false in /info, even though the row was enabled,
// unexpired and under limit.
//
// The shape: the identity has a ClientRecord (attached to NO Xray
// inbound — Xray-less), and its module row was created under the
// derived module name (ModuleClientName = the sanitized client email,
// the name every module create uses), with the row's email left empty
// and the row's stored sub_id its own (the row predates the client
// association; the panel's attach/sync paths match it by derived name
// and only refresh its entitlement, never its sub_id/email). The
// panel's identity rule (moduleRowsForIdentity) matches such a row by
// derived name, but the subscription layer's resolveModuleIdentity
// matched only sub_id / name=email / email — so the Class-C status
// fold, the module-only page branches and the page-context blocks all
// missed the row.
//
// On base code every TestDefect4_*_DerivedNameOnly case below reports
// enabled=false in BOTH /info and the HTML page data (and no per-kind
// block); with the fix all three kinds report enabled=true in both.

func defect4FutureMs() int64 { return time.Now().Add(30 * 24 * time.Hour).UnixMilli() }

func defect4AssertActive(t *testing.T, subId, blockKey string) map[string]any {
	t.Helper()
	router := moduleOnlyRouter()
	code, info := getSubInfo(t, router, subId)
	if code != http.StatusOK {
		t.Fatalf("/info status = %d, want 200", code)
	}
	if info["enabled"] != true {
		t.Fatalf("/info enabled = %v, want true; info=%v", info["enabled"], info)
	}
	if blockKey != "" {
		if block, _ := info[blockKey].(map[string]any); block == nil {
			t.Fatalf("/info %s block missing: %v", blockKey, info[blockKey])
		}
	}

	oldDistFS := distFS
	distFS = testDistFS
	t.Cleanup(func() { distFS = oldDistFS })
	gin.SetMode(gin.TestMode)
	req := httptest.NewRequest(http.MethodGet, "/sub/"+subId, nil)
	req.Host = "sub.example.com"
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("HTML page status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"enabled":true`) {
		t.Fatalf("HTML page data must carry enabled:true; body=%s", w.Body.String())
	}
	return info
}

// Client email "d4user@x" derives the module name "d4user_x".
const defect4Email = "d4user@x"
const defect4Name = "d4user_x"

func TestDefect4_OpenVPNOnly_DerivedNameOnly(t *testing.T) {
	initSubDB(t)
	db := database.GetDB()
	seedClassCClientRecord(t, "d4-ovpn-sub", defect4Email, true)
	u := &model.OpenVPNUser{
		Name: defect4Name, Password: "pw", Email: "", SubId: "d4-row-sub",
		Enable: true, TotalGB: 10, ExpiryTime: defect4FutureMs(),
		InboundIds: "[19]", Scope: model.VpnScopeInbound,
	}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	info := defect4AssertActive(t, "d4-ovpn-sub", "openvpn")
	// The page traffic must come from the module row's plan, not the
	// empty Xray aggregate: 10 GB total, row expiry.
	if got, _ := info["totalByte"].(float64); got != 10*1024*1024*1024 {
		t.Fatalf("totalByte = %v, want the OpenVPN row's 10 GB", info["totalByte"])
	}
}

func TestDefect4_OpenConnectOnly_DerivedNameOnly(t *testing.T) {
	initSubDB(t)
	db := database.GetDB()
	seedClassCClientRecord(t, "d4-oc-sub", defect4Email, true)
	u := &model.OpenConnectUser{
		Name: defect4Name, Password: "pw", Email: "", SubId: "d4-row-sub",
		Enable: true, TotalGB: 10, ExpiryTime: defect4FutureMs(), InboundIds: "[15]",
	}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	defect4AssertActive(t, "d4-oc-sub", "openconnect")
}

func TestDefect4_L2TPOnly_DerivedNameOnly(t *testing.T) {
	initSubDB(t)
	db := database.GetDB()
	seedClassCClientRecord(t, "d4-l2-sub", defect4Email, true)
	if err := db.Create(&model.Setting{Key: "l2tp_psk", Value: "test-psk"}).Error; err != nil {
		t.Fatal(err)
	}
	u := &model.L2TPUser{
		Name: defect4Name, Password: "pw", Email: "", SubId: "d4-row-sub",
		Enable: true, TotalGB: 10, ExpiryTime: defect4FutureMs(), InboundIds: "[17]",
	}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	defect4AssertActive(t, "d4-l2-sub", "l2tp")
}

// Control: the same derived-name shape with the module row DISABLED
// must stay enabled=false — the fix must not invent an active status.
func TestDefect4_DerivedNameOnly_AllDisabled_StaysFalse(t *testing.T) {
	initSubDB(t)
	db := database.GetDB()
	seedClassCClientRecord(t, "d4-off-sub", defect4Email, true)
	u := &model.OpenVPNUser{
		Name: defect4Name, Password: "pw", Email: "", SubId: "d4-row-sub",
		Enable: false, TotalGB: 10, ExpiryTime: defect4FutureMs(),
		InboundIds: "[19]", Scope: model.VpnScopeInbound,
	}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.OpenVPNUser{}).Where("id = ?", u.Id).Update("enable", false).Error; err != nil {
		t.Fatal(err)
	}
	router := moduleOnlyRouter()
	code, info := getSubInfo(t, router, "d4-off-sub")
	if code != http.StatusOK {
		t.Fatalf("/info status = %d, want 200", code)
	}
	if info["enabled"] != false {
		t.Fatalf("disabled derived-name identity: /info enabled = %v, want false", info["enabled"])
	}
}
