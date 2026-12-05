package sub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// H4 regression: a customer whose ONLY identity is an OpenConnect or
// L2TP/IPsec user got a 404 subscription page — buildSubPageData only
// entered the module-only branch for OpenVPN users, even though
// subPageContext renders the OpenConnect / L2TP blocks for any matched
// module identity. These tests seed ONLY the module row (no Xray
// client records, no OpenVPN user) and require a complete page build.

func moduleOnlyRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewSUBController(router.Group("/"))
	return router
}

func getSubInfo(t *testing.T, router *gin.Engine, subId string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/sub/"+subId+"?format=info", nil)
	req.Host = "sub.example.com"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		return w.Code, nil
	}
	var info map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatalf("info body is not valid JSON: %v; body=%s", err, w.Body.String())
	}
	return w.Code, info
}

func TestSubModuleOnlyOpenConnectPage(t *testing.T) {
	initSubDB(t)
	db := database.GetDB()
	if err := db.Create(&model.OpenConnectUser{
		Name: "oc-only", Password: "pw", SubId: "oc-only-sub", Enable: true,
	}).Error; err != nil {
		t.Fatalf("seed openconnect user: %v", err)
	}

	router := moduleOnlyRouter()
	code, info := getSubInfo(t, router, "oc-only-sub")
	if code != http.StatusOK {
		t.Fatalf("OC-only customer: status = %d, want 200 (was 404 before the fix)", code)
	}
	if info["sId"] != "oc-only-sub" {
		t.Fatalf("sId = %v, want oc-only-sub", info["sId"])
	}
	oc, _ := info["openconnect"].(map[string]any)
	if oc == nil {
		t.Fatalf("openconnect block missing from module-only page: %v", info["openconnect"])
	}

	// The HTML page must build too, not just /info.
	oldDistFS := distFS
	distFS = testDistFS
	t.Cleanup(func() { distFS = oldDistFS })
	req := httptest.NewRequest(http.MethodGet, "/sub/oc-only-sub", nil)
	req.Host = "sub.example.com"
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("OC-only HTML page: status = %d, want 200", w.Code)
	}
}

func TestSubModuleOnlyL2TPPage(t *testing.T) {
	initSubDB(t)
	db := database.GetDB()
	if err := db.Create(&model.Setting{Key: "l2tp_psk", Value: "test-psk"}).Error; err != nil {
		t.Fatalf("seed l2tp psk: %v", err)
	}
	if err := db.Create(&model.L2TPUser{
		Name: "l2-only", Password: "pw", SubId: "l2-only-sub", Enable: true,
	}).Error; err != nil {
		t.Fatalf("seed l2tp user: %v", err)
	}

	router := moduleOnlyRouter()
	code, info := getSubInfo(t, router, "l2-only-sub")
	if code != http.StatusOK {
		t.Fatalf("L2TP-only customer: status = %d, want 200 (was 404 before the fix)", code)
	}
	if info["sId"] != "l2-only-sub" {
		t.Fatalf("sId = %v, want l2-only-sub", info["sId"])
	}
	l2tp, _ := info["l2tp"].(map[string]any)
	if l2tp == nil {
		t.Fatalf("l2tp block missing from module-only page: %v", info["l2tp"])
	}
}
