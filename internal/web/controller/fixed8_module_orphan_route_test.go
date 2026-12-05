package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/locale"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
	"github.com/mhsanaei/3x-ui/v3/internal/web/session"
)

// fixed8 gate-level regression tests.
//
// fixed7 fixed the service-layer delete cascade, but the controller
// gate in front of it (moduleOnlyScopeGate → ModuleIdentityInScope)
// resolved existence through the DISPLAY resolver, which excludes
// module-scope OpenVPN rows by design. The live proof on Turkey:
// POST /panel/api/clients/del/{test_all_proto,qyjisncefj,lwn1bwvxvs,
// ksmrx} all returned "client not found or not permitted" even
// though the rows exist — as module-scope cert-adoption orphans.
// The service tests cannot see a gate that refuses before the
// service runs; these tests drive the real routes, like the
// client_scope_route_test.go harness, with the unified service wired
// the way NewClientController wires it.

func newFixed8ClientRouter(t *testing.T, user *model.User) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	store := cookie.NewStore([]byte("fixed8-gate-test-secret"))
	router.Use(sessions.Sessions("3x-ui", store))
	router.Use(func(c *gin.Context) {
		c.Set("I18n", func(_ locale.I18nType, key string, _ ...string) string { return key })
		c.Next()
	})
	router.GET("/test-login", func(c *gin.Context) {
		if err := session.SetLoginUser(c, user); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusOK)
	})

	a := &ClientController{unifiedService: service.NewUnifiedClientService()}
	a.initRouter(router.Group("/clients"))
	return router
}

func fixed8InitDB(t *testing.T) {
	t.Helper()
	dbDir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", dbDir)
	if err := database.InitDB(filepath.Join(dbDir, "x-ui.db")); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.CloseDB() })
}

// seedFixed8Orphan inserts the live orphan shape: the identity's
// only remnant is a module-scope OpenVPN row (cert-adoption
// resurrection) — disabled, empty email, empty entitlement, owner 0.
func seedFixed8Orphan(t *testing.T, name string) {
	t.Helper()
	db := database.GetDB()
	if err := db.Create(&model.OpenVPNUser{
		Name: name, Scope: model.VpnScopeModule,
		SubId: "ec47ad1094c67bef", Email: "", InboundIds: "", OwnerAdminId: 0,
	}).Error; err != nil {
		t.Fatalf("seed orphan: %v", err)
	}
	// Disabled, like the live rows (the column default is true, so
	// the flag is forced with an update, as the adoption path does).
	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", name).
		Update("enable", false).Error; err != nil {
		t.Fatalf("disable orphan: %v", err)
	}
}

func fixed8Login(t *testing.T, router *gin.Engine) []*http.Cookie {
	t.Helper()
	login := httptest.NewRecorder()
	router.ServeHTTP(login, httptest.NewRequest(http.MethodGet, "/test-login", nil))
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d", login.Code)
	}
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login set no cookie")
	}
	return cookies
}

func fixed8Call(router *gin.Engine, cookies []*http.Cookie, method, path string) (bool, string) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	router.ServeHTTP(rec, req)
	body := rec.Body.String()
	var parsed struct {
		Success bool `json:"success"`
	}
	_ = json.Unmarshal([]byte(body), &parsed)
	return parsed.Success, body
}

func fixed8OrphanCount(t *testing.T, name string) int64 {
	t.Helper()
	var n int64
	if err := database.GetDB().Model(&model.OpenVPNUser{}).Where("name = ?", name).Count(&n).Error; err != nil {
		t.Fatalf("count orphan: %v", err)
	}
	return n
}

// TestDeleteModuleScopeOrphanRoute is the live failure end to end:
// an owner deletes an identity whose only remnant is a module-scope
// orphan, through the real clients route. Before fixed8 the gate
// answered "client not found or not permitted" and the row survived.
func TestDeleteModuleScopeOrphanRoute(t *testing.T) {
	fixed8InitDB(t)
	seedFixed8Orphan(t, "qaorphan1")

	ownerRole := &model.AdminRole{
		Name: "fixed8-owner", Slug: "fixed8-owner", OwnerRole: true,
		PermissionsJSON: `{}`, AccessJSON: `{"allowAllGroups":true,"allowAllInbounds":true}`,
	}
	if err := database.GetDB().Create(ownerRole).Error; err != nil {
		t.Fatalf("create owner role: %v", err)
	}
	owner := &model.User{Username: "fixed8-root", RoleId: ownerRole.Id, Status: model.AdminStatusActive}
	if err := database.GetDB().Create(owner).Error; err != nil {
		t.Fatalf("create owner: %v", err)
	}

	router := newFixed8ClientRouter(t, owner)
	cookies := fixed8Login(t, router)

	// The view through the same gate: the orphan is a client.
	if ok, body := fixed8Call(router, cookies, http.MethodGet, "/clients/get/qaorphan1"); !ok {
		t.Fatalf("GET orphan = failure, body=%s", body)
	} else if !strings.Contains(body, `"moduleOnly":true`) {
		t.Fatalf("GET orphan payload lacks moduleOnly, body=%s", body)
	}

	// The delete itself — the request that failed live.
	if ok, body := fixed8Call(router, cookies, http.MethodPost, "/clients/del/qaorphan1"); !ok {
		t.Fatalf("DELETE orphan = failure, body=%s", body)
	}
	if n := fixed8OrphanCount(t, "qaorphan1"); n != 0 {
		t.Fatalf("orphan row survived the route delete (%d rows)", n)
	}

	// And afterwards the identity is really gone.
	if ok, _ := fixed8Call(router, cookies, http.MethodGet, "/clients/get/qaorphan1"); ok {
		t.Fatal("GET after delete still succeeds for the removed orphan")
	}
}

// TestDeleteModuleScopeOrphanRouteScopedAdminDenied: the gate fix
// must not widen RBAC — a non-owner admin whose scope cannot see
// ownerless rows is still refused, and the row survives.
func TestDeleteModuleScopeOrphanRouteScopedAdminDenied(t *testing.T) {
	fixed8InitDB(t)
	seedFixed8Orphan(t, "qaorphan1")

	role := &model.AdminRole{
		Name: "fixed8-own-admin", Slug: "fixed8-own-admin",
		PermissionsJSON: `{"users":{"view":{"scope":2},"delete":{"scope":2}}}`,
		AccessJSON:      `{"allowAllGroups":true,"allowAllInbounds":true}`,
	}
	if err := database.GetDB().Create(role).Error; err != nil {
		t.Fatalf("create role: %v", err)
	}
	admin := &model.User{Username: "fixed8-admin", RoleId: role.Id, Status: model.AdminStatusActive}
	if err := database.GetDB().Create(admin).Error; err != nil {
		t.Fatalf("create admin: %v", err)
	}

	router := newFixed8ClientRouter(t, admin)
	cookies := fixed8Login(t, router)

	ok, body := fixed8Call(router, cookies, http.MethodPost, "/clients/del/qaorphan1")
	if ok {
		t.Fatalf("scoped admin deleted an ownerless orphan, body=%s", body)
	}
	if !strings.Contains(body, "client not found or not permitted") {
		t.Fatalf("denial body lacks the standard message, body=%s", body)
	}
	if n := fixed8OrphanCount(t, "qaorphan1"); n != 1 {
		t.Fatalf("orphan row count after denied delete = %d, want 1", n)
	}
}
