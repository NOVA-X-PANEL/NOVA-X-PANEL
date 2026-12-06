package sub

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// fixed13 Class C regression: the headline subscription status
// (PageData.Enabled, surfaced as the /info top-level "enabled") must be
// the folded identity status — Xray traffic enabled OR any entitled
// module row of the identity enabled. A VPN-only identity whose Xray
// client record exists (enable=1) but is attached to NO Xray inbound has
// no client_traffics row at all, so the traffic-only status reported
// enabled=false / "Inactive" while its own module block said enabled.

func seedClassCClientRecord(t *testing.T, subId, email string, enable bool) *model.ClientRecord {
	t.Helper()
	rec := &model.ClientRecord{Email: email, SubID: subId, UUID: "classc-uuid-" + subId, Enable: enable}
	if err := database.GetDB().Create(rec).Error; err != nil {
		t.Fatalf("seed client record: %v", err)
	}
	return rec
}

func seedClassCL2TP(t *testing.T, subId, email string, enable bool) {
	t.Helper()
	db := database.GetDB()
	if err := db.Create(&model.Setting{Key: "l2tp_psk", Value: "test-psk"}).Error; err != nil {
		t.Fatalf("seed l2tp psk: %v", err)
	}
	u := &model.L2TPUser{
		Name: "l2-" + subId, Password: "pw", Email: email, SubId: subId,
		Enable: enable, InboundIds: "[17]",
	}
	if err := db.Create(u).Error; err != nil {
		t.Fatalf("seed l2tp user: %v", err)
	}
	// GORM's default:true on Enable would resurrect a seeded false.
	if err := db.Model(&model.L2TPUser{}).Where("id = ?", u.Id).Update("enable", enable).Error; err != nil {
		t.Fatalf("force l2tp enable=%v: %v", enable, err)
	}
}

// seedClassCDisabledInbound wires a VLESS inbound whose only client is
// disabled everywhere: inbound settings, clients table and the
// client_traffics row.
func seedClassCDisabledInbound(t *testing.T, subId, tag string, port int) {
	t.Helper()
	db := database.GetDB()
	uuid := "33333333-4444-4555-8666-" + fmt.Sprintf("%012d", port)
	email := tag + "@e"
	settings := fmt.Sprintf(`{"clients":[{"id":%q,"email":%q,"subId":%q,"enable":false}],"decryption":"none"}`, uuid, email, subId)
	ib := &model.Inbound{
		UserId: 1, Tag: tag, Enable: true, Listen: "203.0.113.5", Port: port,
		Protocol: model.VLESS, Remark: tag, Settings: settings,
		StreamSettings: `{"network":"tcp","security":"none"}`,
	}
	if err := db.Create(ib).Error; err != nil {
		t.Fatalf("seed inbound: %v", err)
	}
	client := &model.ClientRecord{Email: email, SubID: subId, UUID: uuid, Enable: false}
	if err := db.Create(client).Error; err != nil {
		t.Fatalf("seed client: %v", err)
	}
	if err := db.Model(&model.ClientRecord{}).Where("id = ?", client.Id).Update("enable", false).Error; err != nil {
		t.Fatalf("force client enable=false: %v", err)
	}
	if err := db.Create(&model.ClientInbound{ClientId: client.Id, InboundId: ib.Id}).Error; err != nil {
		t.Fatalf("seed client_inbound: %v", err)
	}
	if err := db.Create(&xray.ClientTraffic{InboundId: ib.Id, Email: email, Enable: false}).Error; err != nil {
		t.Fatalf("seed client traffic: %v", err)
	}
}

func classCInfoEnabled(t *testing.T, subId string) (map[string]any, bool) {
	t.Helper()
	router := moduleOnlyRouter()
	code, info := getSubInfo(t, router, subId)
	if code != http.StatusOK {
		t.Fatalf("info for %s: status = %d, want 200", subId, code)
	}
	enabled, ok := info["enabled"].(bool)
	if !ok {
		t.Fatalf("info enabled missing/not bool: %v", info["enabled"])
	}
	return info, enabled
}

// Case 1 (+5): the live wowt4fuq9f shape — Xray client record enable=1,
// attached to no Xray inbound, no client_traffics row, L2TP module row
// enabled. Headline must be enabled=true and the per-kind l2tp block
// must keep reporting its own enabled=true exactly as before.
func TestClassC_L2TPOnlyWithClientRecord_Enabled(t *testing.T) {
	initSubDB(t)
	seedClassCClientRecord(t, "wow-sub", "wow@x", true)
	seedClassCL2TP(t, "wow-sub", "wow@x", true)

	info, enabled := classCInfoEnabled(t, "wow-sub")
	if !enabled {
		t.Fatalf("L2TP-only identity with enabled module row: info enabled = false, want true (info=%v)", info)
	}
	l2tp, _ := info["l2tp"].(map[string]any)
	if l2tp == nil {
		t.Fatalf("l2tp block missing: %v", info["l2tp"])
	}
	if l2tp["enabled"] != true {
		t.Fatalf("per-kind l2tp block enabled = %v, want true (unchanged)", l2tp["enabled"])
	}

	// The HTML page data must carry the same folded status.
	oldDistFS := distFS
	distFS = testDistFS
	t.Cleanup(func() { distFS = oldDistFS })
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewSUBController(router.Group("/"))
	req := httptest.NewRequest(http.MethodGet, "/sub/wow-sub", nil)
	req.Host = "sub.example.com"
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("HTML page: status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"enabled":true`) {
		t.Fatalf("HTML page data must carry enabled:true; body=%s", w.Body.String())
	}
}

// Case 2: everything disabled — no traffic row and every module row of
// the identity disabled — stays enabled=false.
func TestClassC_AllDisabled_False(t *testing.T) {
	initSubDB(t)
	seedClassCClientRecord(t, "alloff-sub", "alloff@x", true)
	seedClassCL2TP(t, "alloff-sub", "alloff@x", false)
	ocUser := &model.OpenConnectUser{
		Name: "oc-alloff", Password: "pw", Email: "alloff@x", SubId: "alloff-sub", Enable: false,
	}
	if err := database.GetDB().Create(ocUser).Error; err != nil {
		t.Fatalf("seed openconnect user: %v", err)
	}
	if err := database.GetDB().Model(&model.OpenConnectUser{}).Where("id = ?", ocUser.Id).Update("enable", false).Error; err != nil {
		t.Fatalf("force openconnect enable=false: %v", err)
	}

	_, enabled := classCInfoEnabled(t, "alloff-sub")
	if enabled {
		t.Fatal("all-disabled identity: info enabled = true, want false")
	}
}

// Case 3a: Xray-attached identity with an enabled traffic record is
// unchanged: enabled=true.
func TestClassC_XrayAttachedEnabled_Unchanged(t *testing.T) {
	seedSubDB(t)
	ib := seedSubInbound(t, "xray-sub", "xr", 4499, 1, `{"network":"tcp","security":"none"}`)
	if err := database.GetDB().Create(&xray.ClientTraffic{InboundId: ib.Id, Email: "xr@e", Enable: true}).Error; err != nil {
		t.Fatalf("seed client traffic: %v", err)
	}

	_, enabled := classCInfoEnabled(t, "xray-sub")
	if !enabled {
		t.Fatal("Xray-attached enabled identity: info enabled = false, want true")
	}
}

// Case 3b: Xray-attached identity, traffic disabled and no enabled
// module rows: enabled=false.
func TestClassC_XrayAttachedDisabled_False(t *testing.T) {
	seedSubDB(t)
	seedClassCDisabledInbound(t, "xrayoff-sub", "xoff", 4498)

	_, enabled := classCInfoEnabled(t, "xrayoff-sub")
	if enabled {
		t.Fatal("Xray-attached disabled identity: info enabled = true, want false")
	}
}

// Case 4: mixed identity — Xray traffic disabled but the L2TP module
// row enabled — folds to enabled=true.
func TestClassC_MixedTrafficDisabledModuleEnabled_True(t *testing.T) {
	seedSubDB(t)
	seedClassCDisabledInbound(t, "mixed-sub", "mix", 4497)
	seedClassCL2TP(t, "mixed-sub", "mix@e", true)

	info, enabled := classCInfoEnabled(t, "mixed-sub")
	if !enabled {
		t.Fatalf("mixed identity (traffic disabled, L2TP enabled): info enabled = false, want true (info=%v)", info)
	}
	l2tp, _ := info["l2tp"].(map[string]any)
	if l2tp == nil || l2tp["enabled"] != true {
		t.Fatalf("per-kind l2tp block must stay enabled=true, got %v", info["l2tp"])
	}
}
