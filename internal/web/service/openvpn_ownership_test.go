package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestOpenVPNReconcilePreservesStandaloneUnits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "standalone.conf")
	if err := os.WriteFile(path, []byte("port 1194\nserver 10.8.6.0 255.255.255.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	managed, err := isPanelOpenVPNConfig(path)
	if err != nil || managed {
		t.Fatalf("standalone config classified as panel-managed: %t %v", managed, err)
	}
	if err := requirePanelOpenVPNConfigOrAbsent(path); err == nil {
		t.Fatal("standalone config could be overwritten")
	}

	inbounds := []model.VpnInbound{
		{Kind: model.VpnInboundKindOpenVPN, Name: "standalone"},
		{Kind: model.VpnInboundKindOpenVPN, Name: "disabled"},
	}
	units := panelOpenVPNUnitsForReconcile(inbounds, []string{"standalone", "disabled", "foreign"}, map[string]bool{"standalone": true})
	actions := planOpenVPNDaemonReconcile(inbounds, nil, units, dir)
	if len(actions) != 1 || actions[0].RuntimeName != "disabled" {
		t.Fatalf("unexpected reconcile actions: %+v", actions)
	}
}

func TestOpenVPNReconcileRecognizesGeneratedCertOnlyConfig(t *testing.T) {
	ib := &model.VpnInbound{Id: 55, Kind: model.VpnInboundKindOpenVPN, Name: "managed", Subnet: "10.8.7.0/24"}
	path := filepath.Join(t.TempDir(), "managed.conf")
	cfg := RenderOpenVPNServerConfig(ib, OvpnInboundSettings{AuthMode: "cert"})
	for _, contents := range []string{cfg, cfg[len(openVPNManagedConfigMarker)+1:]} {
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		managed, err := isPanelOpenVPNConfig(path)
		if err != nil || !managed {
			t.Fatalf("panel config classified as standalone: %t %v", managed, err)
		}
	}
}
