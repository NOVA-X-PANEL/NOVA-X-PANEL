package service

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// Regression (fold round, defect #3 follow-on): aggregateSessionsWithCoverage
// treated EVERY registered inbound's silence as partial coverage —
// including DISABLED inbounds, whose daemons are stopped by the panel
// itself and can never answer. With one disabled OpenVPN inbound in the
// registry (e.g. the module placeholder), every traffic-sync pass was
// partial forever, stored sessions were never pruned, and dead sessions
// (including rows left by failed negotiations) kept their users
// "online" in the Clients view indefinitely. Live proof on Turkey
// (2026-12-06): the daemon's management socket reported zero clients
// while two stale rows for a disconnected test user persisted across
// many job cycles.

func TestCoverageCompleteIgnoresDisabledSilence(t *testing.T) {
	required := map[string]bool{"127.0.0.1:7619": true}
	if !coverageComplete(nil, required) {
		t.Fatal("no failures must be complete")
	}
	if !coverageComplete([]string{"127.0.0.1:7606"}, required) {
		t.Fatal("silence of a non-required (disabled) address must not block completeness")
	}
	if coverageComplete([]string{"127.0.0.1:7619"}, required) {
		t.Fatal("silence of a required (enabled) address must make the snapshot partial")
	}
	if coverageComplete([]string{"127.0.0.1:7606", "127.0.0.1:7619"}, required) {
		t.Fatal("any required failure must make the snapshot partial")
	}
}

func TestMgmtAddrCoverageDisabledInboundNotRequired(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	enabled := model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "cov-enabled", Port: 8081, Enable: true, Scope: model.VpnScopeInbound}
	disabled := model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "cov-disabled", Port: 8082, Enable: false, Scope: model.VpnScopeModule}
	if err := db.Create(&enabled).Error; err != nil {
		t.Fatalf("create enabled inbound: %v", err)
	}
	if err := db.Create(&disabled).Error; err != nil {
		t.Fatalf("create disabled inbound: %v", err)
	}
	// The column default is true and GORM treats false as unset on
	// create; persist the disabled state explicitly, as the panel does.
	if err := db.Model(&model.VpnInbound{}).Where("id = ?", disabled.Id).Update("enable", false).Error; err != nil {
		t.Fatalf("disable inbound: %v", err)
	}
	disabled.Enable = false

	svc := &OpenVPNService{}
	addrs, required := svc.mgmtAddrCoverage()
	enabledAddr := ovpnInboundRuntime(&enabled).MgmtAddr
	disabledAddr := ovpnInboundRuntime(&disabled).MgmtAddr
	if enabledAddr == disabledAddr {
		t.Fatalf("test inbounds must derive distinct mgmt addrs, both %s", enabledAddr)
	}
	foundEnabled, foundDisabled := false, false
	for _, a := range addrs {
		if a == enabledAddr {
			foundEnabled = true
		}
		if a == disabledAddr {
			foundDisabled = true
		}
	}
	if !foundEnabled || !foundDisabled {
		t.Fatalf("both inbounds must be polled, addrs=%v", addrs)
	}
	if !required[enabledAddr] {
		t.Fatalf("enabled inbound addr %s must be required", enabledAddr)
	}
	if required[disabledAddr] {
		t.Fatalf("disabled inbound addr %s must NOT be required (its daemon is stopped by design)", disabledAddr)
	}
}
