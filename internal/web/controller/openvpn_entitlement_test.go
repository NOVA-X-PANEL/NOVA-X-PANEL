package controller

import (
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestApplyClientEntitlementEmptyKeepsStored is the regression test for
// the OpenVPN entitlement reset: the panel UI posts form-encoded and
// always includes the inboundIds key, so the old key-presence detection
// read an untouched picker (empty value) as "reset to the default
// inbound". The cross-module rule is: empty value = not supplied = the
// stored entitlement is kept; an explicit "[]" still resets.
func TestApplyClientEntitlementEmptyKeepsStored(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	seed := func(name, stored string) {
		t.Helper()
		if err := db.Create(&model.OpenVPNUser{Name: name, InboundIds: stored}).Error; err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	stored := func(name string) string {
		t.Helper()
		var u model.OpenVPNUser
		if err := db.Where("name = ?", name).First(&u).Error; err != nil {
			t.Fatalf("load %s: %v", name, err)
		}
		return u.InboundIds
	}
	formCtx := func(body string) *gin.Context {
		req := httptest.NewRequest("POST", "/panel/api/openvpn/client/update", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req
		return c
	}

	a := &OpenVPNController{}

	// Empty value (the UI's untouched picker): stored entitlement kept,
	// and the call must be a no-op (nil error, no service round-trip).
	seed("qa-keep", "[2]")
	if err := a.applyClientEntitlement(formCtx("inboundIds="), "qa-keep", "", ""); err != nil {
		t.Fatalf("empty inboundIds: unexpected error: %v", err)
	}
	if got := stored("qa-keep"); got != "[2]" {
		t.Fatalf("empty inboundIds reset the entitlement: got %q, want %q", got, "[2]")
	}

	// Explicit selection is applied. (The trailing CCD sync may error in
	// the test sandbox; the DB write happens first, so assert on it.)
	// The id must be one the registry actually owns: the old version
	// used a literal 3 that no seeded inbound had, so it was silently
	// dropped and the case failed even before the F7 fix made such a
	// drop an error.
	ib := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "qa-ib",
		Scope: model.VpnScopeInbound, Enable: true,
		Port: 1199, Proto: "tcp", Subnet: "10.13.0.0/24",
	}
	if err := db.Create(ib).Error; err != nil {
		t.Fatalf("seed inbound: %v", err)
	}
	sel := fmt.Sprintf("[%d]", ib.Id)
	seed("qa-set", "")
	_ = a.applyClientEntitlement(formCtx(fmt.Sprintf("inboundIds=%%5B%d%%5D", ib.Id)), "qa-set", sel, "")
	if got := stored("qa-set"); got != sel {
		t.Fatalf("explicit selection not applied: got %q, want %q", got, sel)
	}

	// Unknown id: the entitlement step must FAIL (F7) and the stored
	// entitlement must be left untouched.
	seed("qa-bad", "[2]")
	if err := a.applyClientEntitlement(formCtx("inboundIds=%5B9999%5D"), "qa-bad", "[9999]", ""); err == nil {
		t.Fatal("unknown inbound id must fail, got nil error")
	} else if !strings.Contains(err.Error(), "OpenVPN inbound 9999 not found") {
		t.Fatalf("unknown inbound id: err = %q, want it to name inbound 9999", err)
	}
	if got := stored("qa-bad"); got != "[2]" {
		t.Fatalf("unknown inbound id changed the entitlement: got %q, want %q", got, "[2]")
	}

	// Explicit empty array resets to the default (stored "").
	seed("qa-reset", "[2]")
	_ = a.applyClientEntitlement(formCtx("inboundIds=%5B%5D"), "qa-reset", "[]", "")
	if got := stored("qa-reset"); got != "" {
		t.Fatalf("explicit [] must reset to default: got %q, want %q", got, "")
	}
}
