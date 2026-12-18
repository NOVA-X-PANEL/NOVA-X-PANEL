package service

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestOpenVPNSubnetSkipsStandaloneConfigAndRoutedNetworks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "standalone.conf")
	if err := os.WriteFile(path, []byte("port 1194\nserver \"10.8.0.0\" '255.255.254.0'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	occupied, err := configuredOpenVPNSubnets([]string{dir, filepath.Join(dir, "absent")}, "")
	if err != nil {
		t.Fatal(err)
	}
	occupied = append(occupied, netip.MustParsePrefix("10.8.2.128/25"))
	got, err := chooseOpenVPNSubnet("", occupied)
	if err != nil || got != "10.8.3.0/24" {
		t.Fatalf("auto subnet = %q, err = %v", got, err)
	}
	for _, value := range []string{"10.8.1.0/24", "10.8.2.0/24", "10.8.0.0/16", "10.8.3.0/30", "fd00::/64", "invalid"} {
		if got, err := chooseOpenVPNSubnet(value, occupied); err == nil {
			t.Errorf("%s unexpectedly accepted as %s", value, got)
		}
	}
}

func TestOpenVPNSubnetAllocatesAcrossProtocolsAndScopes(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()
	inbounds := []*model.VpnInbound{
		{Kind: model.VpnInboundKindOpenVPN, Name: "relay-udp", Proto: "udp", Port: 8081, RemoteHost: "relay.example", Enable: true},
		{Kind: model.VpnInboundKindOpenVPN, Name: "relay-tcp", Proto: "tcp", Port: 8082, RemoteHost: "relay.example", Scope: model.VpnScopeModule, Enable: true},
	}
	var wg sync.WaitGroup
	errs := make([]error, len(inbounds))
	for i, ib := range inbounds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = svc.CreateInbound(ib)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("inbound %d: %v", i, err)
		}
		prefix := netip.MustParsePrefix(inbounds[i].Subnet)
		serverLine := "server " + prefix.Addr().String() + " 255.255.255.0"
		if cfg := RenderOpenVPNServerConfig(inbounds[i], OvpnInboundSettings{}); !strings.Contains(cfg, serverLine) {
			t.Fatalf("missing %s in rendered daemon config", serverLine)
		}
	}
	if netip.MustParsePrefix(inbounds[0].Subnet).Overlaps(netip.MustParsePrefix(inbounds[1].Subnet)) {
		t.Fatal("allocated overlapping subnets")
	}
	edit := *inbounds[0]
	edit.Subnet = inbounds[1].Subnet
	if err := svc.UpdateInbound(&edit); err == nil {
		t.Fatal("allowed editing into the other inbound's subnet")
	}
}

func TestOpenVPNSubnetLeavesExistingOverlapsInPlace(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	svc := NewVpnInboundService()
	legacy := []model.VpnInbound{
		{Kind: model.VpnInboundKindOpenVPN, Name: "old-udp", Proto: "udp", Subnet: legacyOpenVPNSubnet, Enable: true},
		{Kind: model.VpnInboundKindOpenVPN, Name: "old-tcp", Proto: "tcp", Subnet: legacyOpenVPNSubnet, Enable: true},
	}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	edit := legacy[0]
	edit.Subnet = ""
	edit.Remark = "Keep current subnet"
	if err := svc.UpdateInbound(&edit); err != nil {
		t.Fatal(err)
	}
	fresh := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "fresh", Proto: "udp"}
	if err := svc.CreateInbound(fresh); err != nil {
		t.Fatal(err)
	}
	if fresh.Subnet == legacyOpenVPNSubnet {
		t.Fatal("new inbound was given the existing shared range")
	}
	for _, old := range legacy {
		got, err := svc.GetInbound(old.Id)
		if err != nil || got.Subnet != legacyOpenVPNSubnet {
			t.Fatalf("legacy inbound %s was changed: %+v %v", old.Name, got, err)
		}
	}
	edit.Subnet = "198.18.39.0/24"
	if err := svc.UpdateInbound(&edit); err != nil {
		t.Fatalf("explicit move to a free subnet: %v", err)
	}
}
