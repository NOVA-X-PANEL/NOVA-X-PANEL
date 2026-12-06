package service

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestIPsecInboundPortReads500 pins fixed13 class C-3: IKEv2 and L2TP
// registry rows record port 500 (the shared IKE port) instead of 0, in
// the stored row and in the unified inbounds list payload, while
// OpenVPN and OpenConnect creations keep their configured ports.
func TestIPsecInboundPortReads500(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	// Drop the migration-created IPsec defaults so creation itself is
	// exercised (L2TP is capped at one inbound per host).
	if err := db.Where("kind IN ?", []string{model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP}).
		Delete(&model.VpnInbound{}).Error; err != nil {
		t.Fatalf("clear ipsec defaults: %v", err)
	}

	svc := NewVpnInboundService()

	ike := &model.VpnInbound{Kind: model.VpnInboundKindIKEv2, Name: "ike-b", Enable: true}
	if err := svc.CreateInbound(ike); err != nil {
		t.Fatalf("CreateInbound(ikev2): %v", err)
	}
	if ike.Port != model.VpnInboundIPsecPort {
		t.Fatalf("ikev2 create: Port = %d, want %d", ike.Port, model.VpnInboundIPsecPort)
	}
	if reloaded, err := svc.GetInbound(ike.Id); err != nil || reloaded.Port != 500 {
		t.Fatalf("ikev2 stored row: Port = %+v err %v, want 500", reloaded, err)
	}

	l2 := &model.VpnInbound{Kind: model.VpnInboundKindL2TP, Name: "l2tp-b", Enable: true}
	if err := svc.CreateInbound(l2); err != nil {
		t.Fatalf("CreateInbound(l2tp): %v", err)
	}
	if reloaded, err := svc.GetInbound(l2.Id); err != nil || reloaded.Port != 500 {
		t.Fatalf("l2tp stored row: Port = %+v err %v, want 500", reloaded, err)
	}

	// A caller-supplied port for an IPsec kind is meaningless (the
	// shared stack's IKE port is fixed) and is normalised to 500.
	ike2 := &model.VpnInbound{Kind: model.VpnInboundKindIKEv2, Name: "ike-c", Port: 9999, Enable: true}
	if err := svc.CreateInbound(ike2); err != nil {
		t.Fatalf("CreateInbound(ikev2 #2): %v", err)
	}
	if reloaded, err := svc.GetInbound(ike2.Id); err != nil || reloaded.Port != 500 {
		t.Fatalf("ikev2 supplied-port row: Port = %+v err %v, want 500", reloaded, err)
	}

	// An edit payload carrying port 0 must not revert the value.
	ike.Port = 0
	ike.Remark = "edited"
	if err := svc.UpdateInbound(ike); err != nil {
		t.Fatalf("UpdateInbound(ikev2): %v", err)
	}
	if reloaded, err := svc.GetInbound(ike.Id); err != nil || reloaded.Port != 500 {
		t.Fatalf("ikev2 after update: Port = %+v err %v, want 500", reloaded, err)
	}

	// The unified inbounds list payload shows 500 for both IPsec kinds.
	entries, err := NewUnifiedInboundService().ListUnifiedInbounds(
		InboundAccessScope{All: true},
		map[string]bool{model.VpnInboundKindIKEv2: true, model.VpnInboundKindL2TP: true},
	)
	if err != nil {
		t.Fatalf("ListUnifiedInbounds: %v", err)
	}
	seen := map[string]int{}
	for _, e := range entries {
		if e.Family == "vpn" {
			seen[e.Kind] = e.Port
		}
	}
	if seen[model.VpnInboundKindIKEv2] != 500 || seen[model.VpnInboundKindL2TP] != 500 {
		t.Fatalf("unified list ipsec ports = %v, want ikev2=500 l2tp=500", seen)
	}

	// OpenConnect and OpenVPN creations keep their configured ports.
	oc := &model.VpnInbound{Kind: model.VpnInboundKindOpenConnect, Name: "oc-b", Port: 4443, Enable: true}
	if err := svc.CreateInbound(oc); err != nil {
		t.Fatalf("CreateInbound(openconnect): %v", err)
	}
	if reloaded, err := svc.GetInbound(oc.Id); err != nil || reloaded.Port != 4443 {
		t.Fatalf("openconnect stored row: Port = %+v err %v, want 4443", reloaded, err)
	}
	ovpn := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "ovpn-b", Port: 1197, Proto: "udp", Enable: true}
	if err := svc.CreateInbound(ovpn); err != nil {
		t.Fatalf("CreateInbound(openvpn): %v", err)
	}
	if reloaded, err := svc.GetInbound(ovpn.Id); err != nil || reloaded.Port != 1197 {
		t.Fatalf("openvpn stored row: Port = %+v err %v, want 1197", reloaded, err)
	}
}
