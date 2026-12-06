package controller

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/locale"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// fixed13 controller-level test: the unified create endpoint refuses
// a mixed OpenVPN credential entry (exactly one of username/password)
// before anything is created. The empty/filled create matrix is
// covered at the service level (the handler delegates to
// AttachModulesToClient verbatim); this pins the HTTP boundary the
// brief assigns to the controller.

func TestFixed13CreateMixedOpenVPNCredentialsRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dbDir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", dbDir)
	if err := database.InitDB(filepath.Join(dbDir, "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })

	// Seed the default OpenVPN inbound the selection points at.
	ovpnDef, err := service.NewVpnInboundService().DefaultInbound(model.VpnInboundKindOpenVPN)
	if err != nil || ovpnDef == nil {
		t.Fatalf("default openvpn inbound: %v", err)
	}

	a := &ClientController{unifiedService: service.NewUnifiedClientService()}
	router := gin.New()
	store := cookie.NewStore([]byte("fixed13-controller-test-secret"))
	router.Use(sessions.Sessions("3x-ui", store))
	router.Use(func(c *gin.Context) {
		c.Set("I18n", func(_ locale.I18nType, key string, _ ...string) string { return key })
		c.Next()
	})
	router.POST("/clients/add", a.create)

	for _, creds := range []string{
		`{"username":"only-name","password":""}`,
		`{"username":"","password":"only-pw"}`,
	} {
		body := `{"client":{"email":"mixed13@x","subId":"sub-mixed13","enable":true},` +
			`"inboundIds":[],` +
			`"vpnInboundIds":{"openvpn":[` + strconv.Itoa(ovpnDef.Id) + `]},` +
			`"vpnCredentials":{"openvpn":` + creds + `}}`
		req := httptest.NewRequest(http.MethodPost, "/clients/add", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if !strings.Contains(w.Body.String(), "OpenVPN username and password must be provided together") {
			t.Fatalf("mixed creds %s: body = %s, want the pair-required error", creds, w.Body.String())
		}
	}
	// Nothing was created: no Xray record, no module row.
	if rec, _ := (&service.ClientService{}).GetRecordByEmail(nil, "mixed13@x"); rec != nil {
		t.Fatalf("mixed create left a client record: %+v", rec)
	}
	var count int64
	database.GetDB().Model(&model.OpenVPNUser{}).Where("sub_id = ?", "sub-mixed13").Count(&count)
	if count != 0 {
		t.Fatal("mixed create left an OpenVPN row")
	}
}
