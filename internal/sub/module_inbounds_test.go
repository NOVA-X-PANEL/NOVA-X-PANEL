package sub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestSubInfoMultiInboundDelivery seeds one identity with rows in all
// three modules plus extra inbounds, and checks the /info payload gains
// the per-inbound delivery data (OpenVPN profiles + all-in-one URL,
// OpenConnect servers, IKEv2 artifact sets) while the legacy fields keep
// describing the default inbound.
func TestSubInfoMultiInboundDelivery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	initSubDB(t)
	db := database.GetDB()
	seedInfoEndpointSub(t, "multi-sub", "multi@x")
	if err := db.Create(&model.Setting{Key: "l2tp_psk", Value: "test-psk"}).Error; err != nil {
		t.Fatal(err)
	}

	// Extra inbounds beyond the migration-created defaults.
	ovpnB := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "eu-west", Remark: "EU", Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true}
	if err := db.Create(ovpnB).Error; err != nil {
		t.Fatal(err)
	}
	ovpnHidden := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "hidden", Port: 1197, Proto: "udp", Subnet: "10.10.0.0/24", Enable: true}
	if err := db.Create(ovpnHidden).Error; err != nil {
		t.Fatal(err)
	}
	ikeB := &model.VpnInbound{Kind: model.VpnInboundKindIKEv2, Name: "ikev2-b", Remark: "B", Enable: true}
	if err := db.Create(ikeB).Error; err != nil {
		t.Fatal(err)
	}
	var ovpnDefault, ikeDefault, l2tpDefault model.VpnInbound
	if err := db.Where("kind = ? AND is_default = ?", model.VpnInboundKindOpenVPN, true).First(&ovpnDefault).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("kind = ? AND is_default = ?", model.VpnInboundKindIKEv2, true).First(&ikeDefault).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("kind = ? AND is_default = ?", model.VpnInboundKindL2TP, true).First(&l2tpDefault).Error; err != nil {
		t.Fatal(err)
	}

	// The OpenVPN user is entitled to the default + eu-west, NOT "hidden".
	if err := db.Create(&model.OpenVPNUser{
		Name: "multi-ovpn", Password: "pw", SubId: "multi-sub", Enable: true,
		InboundIds: model.FormatInboundIds([]int{ovpnDefault.Id, ovpnB.Id}),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.OpenConnectUser{
		Name: "multi-oc", Password: "pw", SubId: "multi-sub", Enable: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.L2TPUser{
		Name: "multi-l2", Password: "pw", SubId: "multi-sub", Enable: true,
		InboundIds: model.FormatInboundIds([]int{ikeDefault.Id, ikeB.Id, l2tpDefault.Id}),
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

	w := get("/sub/multi-sub?format=info")
	if w.Code != http.StatusOK {
		t.Fatalf("info status = %d; body=%s", w.Code, w.Body.String())
	}
	var info map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatalf("info JSON: %v", err)
	}

	ovpn, _ := info["openvpn"].(map[string]any)
	if ovpn == nil {
		t.Fatalf("openvpn block missing: %v", info["openvpn"])
	}
	profiles, _ := ovpn["profiles"].([]any)
	if len(profiles) != 2 {
		t.Fatalf("expected 2 entitled openvpn profiles, got %v", ovpn["profiles"])
	}
	for _, p := range profiles {
		pm, _ := p.(map[string]any)
		if strings.Contains(pm["downloadUrl"].(string), "hidden") {
			t.Fatal("non-entitled inbound leaked into profiles")
		}
		if !strings.Contains(pm["downloadUrl"].(string), "/ovpn/") {
			t.Fatalf("profile downloadUrl malformed: %v", pm["downloadUrl"])
		}
		// Each profile carries its inbound's transport so the page can label
		// the file precisely (proto + public port).
		switch pm["name"] {
		case "eu-west":
			if pm["proto"] != "udp" || pm["port"] != float64(1196) {
				t.Fatalf("eu-west profile transport = %v/%v, want udp/1196", pm["proto"], pm["port"])
			}
		case ovpnDefault.Name:
			if pm["proto"] != ovpnDefault.Proto || pm["port"] != float64(ovpnDefault.PublicRemotePort()) {
				t.Fatalf("default profile transport = %v/%v, want %v/%v",
					pm["proto"], pm["port"], ovpnDefault.Proto, ovpnDefault.PublicRemotePort())
			}
		default:
			t.Fatalf("unexpected profile: %v", pm["name"])
		}
	}
	if ovpn["allInOneUrl"] == nil || !strings.Contains(ovpn["allInOneUrl"].(string), "/openvpn-all.ovpn") {
		t.Fatalf("allInOneUrl missing with 2 profiles: %v", ovpn["allInOneUrl"])
	}
	if ovpn["downloadUrl"] == nil {
		t.Fatal("legacy downloadUrl must stay present")
	}

	oc, _ := info["openconnect"].(map[string]any)
	if oc == nil {
		t.Fatalf("openconnect block missing: %v", info["openconnect"])
	}
	servers, _ := oc["servers"].([]any)
	if len(servers) != 1 {
		t.Fatalf("expected exactly the default openconnect server, got %v", oc["servers"])
	}
	srv, _ := servers[0].(map[string]any)
	if srv["qrUrl"] == nil || !strings.Contains(srv["qrUrl"].(string), "/openconnect-qr?inbound=default") {
		t.Fatalf("server qrUrl malformed: %v", srv["qrUrl"])
	}

	l2tp, _ := info["l2tp"].(map[string]any)
	if l2tp == nil {
		t.Fatalf("l2tp block missing: %v", info["l2tp"])
	}
	ikeServers, _ := l2tp["ikev2Servers"].([]any)
	if len(ikeServers) != 2 {
		t.Fatalf("expected 2 ikev2 servers, got %v", l2tp["ikev2Servers"])
	}
	for _, s := range ikeServers {
		sm, _ := s.(map[string]any)
		for _, key := range []string{"mobileconfigUrl", "sswanUrl", "windowsScriptUrl"} {
			if sm[key] == nil || !strings.Contains(sm[key].(string), "?inbound=") {
				t.Fatalf("ikev2 server %v missing %s", sm["name"], key)
			}
		}
	}
	if l2tp["windowsScriptUrl"] == nil || !strings.Contains(l2tp["windowsScriptUrl"].(string), "/l2tp.ps1") {
		t.Fatalf("l2tp windowsScriptUrl missing: %v", l2tp["windowsScriptUrl"])
	}
	if l2tp["psk"] == nil || l2tp["mobileconfigUrl"] == nil {
		t.Fatal("legacy l2tp fields must stay present")
	}

	// QR endpoint: PNG for an entitled inbound, 404 for an unknown one.
	w = get("/sub/multi-sub/openconnect-qr?inbound=default")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("qr status=%d ct=%q", w.Code, w.Header().Get("Content-Type"))
	}
	if body := w.Body.Bytes(); len(body) < 8 || string(body[:4]) != "\x89PNG" {
		t.Fatal("qr body is not a PNG")
	}

	// L2TP Windows script carries the NAT-T registry fix.
	w = get("/sub/multi-sub/l2tp.ps1")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "AssumeUDPEncapsulationContextOnSendRule") {
		t.Fatalf("l2tp.ps1 status=%d body=%s", w.Code, w.Body.String())
	}

	// IKEv2 strongSwan profile is valid JSON for an entitled inbound.
	w = get("/sub/multi-sub/ikev2.sswan?inbound=ikev2-b")
	if w.Code != http.StatusOK {
		t.Fatalf("sswan status=%d body=%s", w.Code, w.Body.String())
	}
	var profile map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &profile); err != nil {
		t.Fatalf("sswan is not JSON: %v", err)
	}
	if profile["type"] != "ikev2-eap" {
		t.Fatalf("sswan type = %v", profile["type"])
	}

	// A non-entitled OpenVPN inbound must not resolve.
	w = get("/sub/multi-sub/ovpn/hidden")
	if w.Code != http.StatusNotFound {
		t.Fatalf("non-entitled inbound profile status = %d, want 404", w.Code)
	}
	// Unknown subscriptions get nothing.
	w = get("/sub/no-such-sub/openconnect-qr")
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown sub qr status = %d, want 404", w.Code)
	}
}
