package service

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestUpdateClientEntitlementTruthful pins F7 (cycle-2): attaching an
// inbound id the client's own scope does not own must FAIL LOUDLY —
// never silently store an empty inbound_ids. A nonexistent id and a valid
// id of the OTHER scope are both errors naming the id; a valid
// own-scope id attaches.
func TestUpdateClientEntitlementTruthful(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	svc := NewOpenVPNService()
	ibSvc := NewVpnInboundService()

	// The migration's inbound-scope default ("server").
	inDefault, err := ibSvc.DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeInbound)
	if err != nil || inDefault == nil {
		t.Fatalf("inbound-scope default: %v (%v)", inDefault, err)
	}
	// A module-scope inbound to attach successfully.
	modIB := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "modf7", Remark: "Module F7",
		Port: 1199, Proto: "tcp", Subnet: "10.13.0.0/24", Enable: true,
		Scope: model.VpnScopeModule, Settings: `{"authMode":"userpass"}`,
	}
	if err := ibSvc.CreateInbound(modIB); err != nil {
		t.Fatalf("CreateInbound(module): %v", err)
	}

	user := &model.OpenVPNUser{Name: "f7mod", Enable: true, Scope: model.VpnScopeModule}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}
	stored := func() string {
		var row model.OpenVPNUser
		if err := db.Where("name = ?", "f7mod").First(&row).Error; err != nil {
			t.Fatalf("read user: %v", err)
		}
		return row.InboundIds
	}

	// Nonexistent id: error naming it, row untouched.
	if err := svc.UpdateClientEntitlement("f7mod", "[9999]", "", true, false); err == nil {
		t.Fatal("nonexistent inbound id must fail")
	} else if !strings.Contains(err.Error(), "OpenVPN inbound 9999 not found") {
		t.Fatalf("nonexistent id: err = %q, want it to name inbound 9999", err)
	}
	if got := stored(); got != "" {
		t.Fatalf("nonexistent id: stored inbound_ids = %q, want empty (unchanged)", got)
	}

	// Valid id of the OTHER scope: error naming it and the scope.
	inId := fmt.Sprintf("[%d]", inDefault.Id)
	if err := svc.UpdateClientEntitlement("f7mod", inId, "", true, false); err == nil {
		t.Fatal("other-scope inbound id must fail")
	} else if !strings.Contains(err.Error(), fmt.Sprintf("OpenVPN inbound %d not found in this client's scope", inDefault.Id)) {
		t.Fatalf("other-scope id: err = %q", err)
	}
	if got := stored(); got != "" {
		t.Fatalf("other-scope id: stored inbound_ids = %q, want empty (unchanged)", got)
	}

	// Valid own-scope id: attaches.
	modId := fmt.Sprintf("[%d]", modIB.Id)
	if err := svc.UpdateClientEntitlement("f7mod", modId, "", true, false); err != nil {
		t.Fatalf("own-scope id must attach: %v", err)
	}
	if got := stored(); got != modId {
		t.Fatalf("own-scope id: stored inbound_ids = %q, want %q", got, modId)
	}

	// Explicit reset "[]": no error, entitlement cleared.
	if err := svc.UpdateClientEntitlement("f7mod", "[]", "", true, false); err != nil {
		t.Fatalf("explicit reset must not fail: %v", err)
	}
	if got := stored(); got != "" {
		t.Fatalf("explicit reset: stored inbound_ids = %q, want empty", got)
	}
}
