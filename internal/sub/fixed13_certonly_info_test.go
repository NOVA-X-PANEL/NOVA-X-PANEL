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

// fixed13: the subscription /info payload omits the OpenVPN
// username/password for a certificate-only user (there are no
// credentials to show) and keeps them for a username+password user.

func fixed13Info(t *testing.T, subId string) map[string]any {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewSUBController(router.Group("/"))
	req := httptest.NewRequest(http.MethodGet, "/sub/"+subId+"?format=info", nil)
	req.Host = "sub.example.com"
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", w.Code, w.Body.String())
	}
	var info map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatalf("info JSON: %v; body=%s", err, w.Body.String())
	}
	return info
}

func TestFixed13SubInfoCertOnlyOmitsCredentials(t *testing.T) {
	initSubDB(t)
	db := database.GetDB()

	seed := func(subId, email, name, password string, certOnly bool) {
		if err := db.Create(&model.ClientRecord{Email: email, SubID: subId, UUID: "f13-uuid-" + subId, Enable: true}).Error; err != nil {
			t.Fatalf("seed record: %v", err)
		}
		u := &model.OpenVPNUser{Name: name, Password: password, Enable: true, Scope: model.VpnScopeInbound, SubId: subId, Email: email, CertOnly: certOnly}
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("seed ovpn user: %v", err)
		}
		if certOnly {
			// Create drops a false Enable but CertOnly=true survives;
			// force the column either way so the row shape is exact.
			if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", name).Update("cert_only", true).Error; err != nil {
				t.Fatalf("force cert_only: %v", err)
			}
		}
	}
	seed("f13-cert-sub", "cert13@x", "f13certuser", "", true)
	seed("f13-pass-sub", "pass13@x", "f13passuser", "pw-13", false)

	info := fixed13Info(t, "f13-cert-sub")
	ovpn, _ := info["openvpn"].(map[string]any)
	if ovpn == nil {
		t.Fatalf("cert-only info has no openvpn block: %v", info)
	}
	if _, present := ovpn["password"]; present {
		t.Fatalf("cert-only openvpn block must omit password: %v", ovpn)
	}
	vpn, _ := info["vpn"].(map[string]any)
	if vpn == nil {
		t.Fatalf("cert-only info has no vpn block: %v", info)
	}
	if _, present := vpn["username"]; present {
		t.Fatalf("cert-only vpn block must omit username: %v", vpn)
	}
	if _, present := vpn["password"]; present {
		t.Fatalf("cert-only vpn block must omit password: %v", vpn)
	}

	info = fixed13Info(t, "f13-pass-sub")
	ovpn, _ = info["openvpn"].(map[string]any)
	if ovpn == nil || ovpn["password"] != "pw-13" {
		t.Fatalf("userpass openvpn block = %v, want password pw-13", ovpn)
	}
	vpn, _ = info["vpn"].(map[string]any)
	if vpn == nil || vpn["username"] != "f13passuser" || vpn["password"] != "pw-13" {
		t.Fatalf("userpass vpn block = %v, want username/password", vpn)
	}
}
