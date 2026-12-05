package sub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// TestSubInfoAfterSoleInboundDelete pins the subscription layer's
// tolerance for a kind whose ONLY inbound was deleted: a user entitled
// solely to that inbound still gets HTTP 200 from /info, with the
// protocol's per-inbound delivery lists simply empty — no stale
// profile, no error, no 500.
func TestSubInfoAfterSoleInboundDelete(t *testing.T) {
	gin.SetMode(gin.TestMode)
	initSubDB(t)
	db := database.GetDB()
	seedInfoEndpointSub(t, "sole-sub", "sole@x")

	var ovpnDefault, ocDefault model.VpnInbound
	if err := db.Where("kind = ? AND is_default = ?", model.VpnInboundKindOpenVPN, true).First(&ovpnDefault).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("kind = ? AND is_default = ?", model.VpnInboundKindOpenConnect, true).First(&ocDefault).Error; err != nil {
		t.Fatal(err)
	}

	// One identity whose module rows are entitled ONLY to the sole
	// defaults that are about to be deleted.
	if err := db.Create(&model.OpenVPNUser{
		Name: "sole-ovpn", Password: "pw", SubId: "sole-sub", Enable: true,
		InboundIds: model.FormatInboundIds([]int{ovpnDefault.Id}),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.OpenConnectUser{
		Name: "sole-oc", Password: "pw", SubId: "sole-sub", Enable: true,
		InboundIds: model.FormatInboundIds([]int{ocDefault.Id}),
	}).Error; err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	NewSUBController(router.Group("/"))
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "sub.example.com"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	fetchInfo := func() map[string]any {
		w := get("/sub/sole-sub?format=info")
		if w.Code != http.StatusOK {
			t.Fatalf("info status = %d; body=%s", w.Code, w.Body.String())
		}
		var info map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
			t.Fatalf("info JSON: %v", err)
		}
		return info
	}

	// Sanity: before the deletes, exactly one profile/server is served.
	info := fetchInfo()
	if profiles, _ := info["openvpn"].(map[string]any)["profiles"].([]any); len(profiles) != 1 {
		t.Fatalf("pre-delete: expected 1 openvpn profile, got %v", info["openvpn"])
	}
	if servers, _ := info["openconnect"].(map[string]any)["servers"].([]any); len(servers) != 1 {
		t.Fatalf("pre-delete: expected 1 openconnect server, got %v", info["openconnect"])
	}

	// Delete both sole defaults through the registry service.
	svc := service.NewVpnInboundService()
	if err := svc.DeleteInbound(ovpnDefault.Id); err != nil {
		t.Fatalf("delete sole openvpn default: %v", err)
	}
	if err := svc.DeleteInbound(ocDefault.Id); err != nil {
		t.Fatalf("delete sole openconnect default: %v", err)
	}

	// The users survive (inbound deletes never touch user rows)...
	var userCount int64
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", "sole-ovpn").Count(&userCount).Error; err != nil || userCount != 1 {
		t.Fatalf("openvpn user must survive: count=%d err=%v", userCount, err)
	}
	if err := db.Model(&model.OpenConnectUser{}).Where("name = ?", "sole-oc").Count(&userCount).Error; err != nil || userCount != 1 {
		t.Fatalf("openconnect user must survive: count=%d err=%v", userCount, err)
	}

	// ...and /info still answers 200 with both delivery lists empty.
	info = fetchInfo()
	if profiles, _ := info["openvpn"].(map[string]any)["profiles"].([]any); len(profiles) != 0 {
		t.Fatalf("post-delete: openvpn profiles must be empty, got %v", info["openvpn"])
	}
	if servers, _ := info["openconnect"].(map[string]any)["servers"].([]any); len(servers) != 0 {
		t.Fatalf("post-delete: openconnect servers must be empty, got %v", info["openconnect"])
	}

	// The deleted inbound's per-inbound download endpoint is a clean
	// 404, not a 500.
	if w := get("/sub/sole-sub/ovpn/" + ovpnDefault.Name); w.Code != http.StatusNotFound {
		t.Fatalf("deleted inbound profile status = %d, want 404", w.Code)
	}
}
