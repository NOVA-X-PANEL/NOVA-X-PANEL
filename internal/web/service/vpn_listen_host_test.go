package service

import (
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/entity"
)

// --- Feature A: the VPN inbound listen address (remoteHost) -------------

// TestVpnInboundListenAddressValidation pins the create/update contract:
// a custom listen address must be a bare IP or hostname (the Xray share
// address rules); automatic mode is the empty string.
func TestVpnInboundListenAddressValidation(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()

	for _, bad := range []string{"https://vpn.example.com", "vpn.example.com:1194", "vpn.example.com/path", "//vpn.example.com", "user@vpn.example.com"} {
		ib := &model.VpnInbound{Kind: model.VpnInboundKindOpenVPN, Name: "listen-bad", Port: 1300, RemoteHost: bad}
		if err := svc.CreateInbound(ib); err == nil {
			t.Fatalf("CreateInbound with listen address %q must be rejected", bad)
		}
	}

	ib := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "listen-ok", Port: 1301,
		Proto: "udp", Subnet: "10.30.0.0/24", RemoteHost: "  vpn.example.com  ", Enable: true,
	}
	if err := svc.CreateInbound(ib); err != nil {
		t.Fatalf("CreateInbound: %v", err)
	}
	if ib.RemoteHost != "vpn.example.com" {
		t.Fatalf("RemoteHost = %q, want trimmed %q", ib.RemoteHost, "vpn.example.com")
	}

	// Update with an invalid address is rejected; clearing back to
	// automatic (empty) is accepted and stored empty.
	upd := &model.VpnInbound{Id: ib.Id, RemoteHost: "http://nope"}
	if err := svc.UpdateInbound(upd); err == nil {
		t.Fatal("UpdateInbound with a scheme in the listen address must be rejected")
	}
	upd.RemoteHost = ""
	if err := svc.UpdateInbound(upd); err != nil {
		t.Fatalf("UpdateInbound clearing the listen address: %v", err)
	}
	got, err := svc.GetInbound(ib.Id)
	if err != nil {
		t.Fatalf("GetInbound: %v", err)
	}
	if got.RemoteHost != "" {
		t.Fatalf("RemoteHost after clearing = %q, want empty (automatic)", got.RemoteHost)
	}
}

// TestVpnListenAddressDelivery proves a custom listen address is what
// each kind's delivery resolver hands to clients, and that automatic
// mode keeps the pre-existing resolution chain (module setting here).
func TestVpnListenAddressDelivery(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()

	// OpenVPN: custom host + remote port win.
	ovpn := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "listen-ovpn", Port: 1302, Proto: "udp",
		Subnet: "10.31.0.0/24", RemoteHost: "198.51.100.23", RemotePort: 8443, Enable: true,
	}
	if err := svc.CreateInbound(ovpn); err != nil {
		t.Fatalf("CreateInbound openvpn: %v", err)
	}
	host, port, _ := openVPNInboundRemote(ovpn)
	if host != "198.51.100.23" || port != 8443 {
		t.Fatalf("openVPNInboundRemote = %s:%d, want 198.51.100.23:8443", host, port)
	}

	// OpenVPN automatic: falls back to the module remote-host setting.
	if err := moduleSettingSet("openvpn_remote_host", "192.0.2.55"); err != nil {
		t.Fatalf("moduleSettingSet: %v", err)
	}
	auto := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "listen-auto", Port: 1303, Proto: "udp",
		Subnet: "10.32.0.0/24", Enable: true,
	}
	if err := svc.CreateInbound(auto); err != nil {
		t.Fatalf("CreateInbound openvpn auto: %v", err)
	}
	if host, _, _ := openVPNInboundRemote(auto); host != "192.0.2.55" {
		t.Fatalf("automatic openVPNInboundRemote host = %q, want module setting 192.0.2.55", host)
	}

	// OpenConnect: ConnectHostPort delivers the custom address.
	oc := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenConnect, Name: "listen-oc", Port: 4443,
		RemoteHost: "oc.example.com", Enable: true,
	}
	if err := svc.CreateInbound(oc); err != nil {
		t.Fatalf("CreateInbound openconnect: %v", err)
	}
	ocSvc := NewOpenConnectService()
	if h, p := ocSvc.ConnectHostPort(oc); h != "oc.example.com" || p != "4443" {
		t.Fatalf("ConnectHostPort = %s:%s, want oc.example.com:4443", h, p)
	}

	// IKEv2: IKEv2ServerFor delivers the custom address as server+remoteId.
	ike := &model.VpnInbound{
		Kind: model.VpnInboundKindIKEv2, Name: "listen-ike", RemoteHost: "ike.example.com", Enable: true,
	}
	if err := svc.CreateInbound(ike); err != nil {
		t.Fatalf("CreateInbound ikev2: %v", err)
	}
	l2 := &L2TPService{}
	if server, remoteId := l2.IKEv2ServerFor(ike); server != "ike.example.com" || remoteId != "ike.example.com" {
		t.Fatalf("IKEv2ServerFor = (%q, %q), want ike.example.com twice", server, remoteId)
	}

	// IKEv2 automatic: the module remote host setting still applies.
	if err := moduleSettingSet("l2tp_remote_host", "l2.example.com"); err != nil {
		t.Fatalf("moduleSettingSet l2tp: %v", err)
	}
	ikeAuto := &model.VpnInbound{Kind: model.VpnInboundKindIKEv2, Name: "listen-ike-auto", Enable: true}
	if server, _ := l2.IKEv2ServerFor(ikeAuto); server != "l2.example.com" {
		t.Fatalf("automatic IKEv2ServerFor = %q, want l2.example.com", server)
	}
}

// TestOpenVPNLocalBindDirective pins the daemon side of Feature A: the
// rendered server config gains a `local` line only when the custom
// listen address is an IP literal assigned to a local interface.
func TestOpenVPNLocalBindDirective(t *testing.T) {
	orig := localInterfaceAddrs
	localInterfaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("10.0.0.5"), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.ParseIP("192.168.1.10"), Mask: net.CIDRMask(24, 32)},
		}, nil
	}
	t.Cleanup(func() { localInterfaceAddrs = orig })

	settings := OvpnInboundSettings{AuthMode: "userpass"}
	mk := func(remoteHost string) *model.VpnInbound {
		return &model.VpnInbound{
			Kind: model.VpnInboundKindOpenVPN, Name: "bind-test", Port: 1400,
			Proto: "udp", Subnet: "10.40.0.0/24", RemoteHost: remoteHost, Enable: true,
		}
	}

	if cfg := RenderOpenVPNServerConfig(mk("192.168.1.10"), settings); !strings.Contains(cfg, "local 192.168.1.10\n") {
		t.Fatalf("locally assigned listen IP must render a local directive:\n%s", cfg)
	}
	if cfg := RenderOpenVPNServerConfig(mk("203.0.113.9"), settings); strings.Contains(cfg, "\nlocal ") {
		t.Fatalf("non-local listen IP must stay advertise-only:\n%s", cfg)
	}
	if cfg := RenderOpenVPNServerConfig(mk("vpn.example.com"), settings); strings.Contains(cfg, "\nlocal ") {
		t.Fatalf("hostname listen address must stay advertise-only:\n%s", cfg)
	}
	if cfg := RenderOpenVPNServerConfig(mk(""), settings); strings.Contains(cfg, "\nlocal ") {
		t.Fatalf("automatic mode must not render a local directive:\n%s", cfg)
	}
}

// --- Feature B: hosts attached to VPN inbounds ---------------------------

func mkVpnHostGroup(t *testing.T, svc *HostService, kind string, inboundId int, remark, addr string, port int, sni string) *entity.HostGroup {
	t.Helper()
	created, err := svc.AddHostGroup(&entity.HostGroup{
		InboundIds:  []int{inboundId},
		InboundKind: kind,
		Remark:      remark,
		Hosts:       []string{addr},
		Port:        port,
		Sni:         sni,
	})
	if err != nil {
		t.Fatalf("AddHostGroup(%s): %v", remark, err)
	}
	g, err := svc.GetHostGroup(created[0].GroupId)
	if err != nil {
		t.Fatalf("GetHostGroup(%s): %v", remark, err)
	}
	return g
}

// TestVpnHostOverrideDelivery proves a host attached to a VPN inbound
// changes the delivered server address (and port / IKEv2 remoteId) for
// every kind, through the same resolvers the subscription layer uses.
func TestVpnHostOverrideDelivery(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	reg := NewVpnInboundService()
	hosts := &HostService{}

	// OpenVPN: host address + port override the inbound's own endpoint.
	ovpn := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "host-ovpn", Port: 1310, Proto: "udp",
		Subnet: "10.33.0.0/24", RemoteHost: "direct.example.com", RemotePort: 1194, Enable: true,
	}
	if err := reg.CreateInbound(ovpn); err != nil {
		t.Fatalf("CreateInbound openvpn: %v", err)
	}
	mkVpnHostGroup(t, hosts, model.VpnInboundKindOpenVPN, ovpn.Id, "ovpn-cdn", "cdn.example.com", 8443, "")
	if host, port, _ := openVPNInboundRemote(ovpn); host != "cdn.example.com" || port != 8443 {
		t.Fatalf("openVPNInboundRemote with host = %s:%d, want cdn.example.com:8443", host, port)
	}

	// Disabling the host restores the inbound's own endpoint.
	if err := db.Model(&model.Host{}).Where("inbound_kind = ?", model.VpnInboundKindOpenVPN).
		Update("is_disabled", true).Error; err != nil {
		t.Fatalf("disable host: %v", err)
	}
	if host, port, _ := openVPNInboundRemote(ovpn); host != "direct.example.com" || port != 1194 {
		t.Fatalf("openVPNInboundRemote after disable = %s:%d, want direct.example.com:1194", host, port)
	}
	if err := db.Model(&model.Host{}).Where("inbound_kind = ?", model.VpnInboundKindOpenVPN).
		Update("is_disabled", false).Error; err != nil {
		t.Fatalf("re-enable host: %v", err)
	}

	// IKEv2: host address is the server; the host SNI is the remoteId.
	ike := &model.VpnInbound{Kind: model.VpnInboundKindIKEv2, Name: "host-ike", Enable: true}
	if err := reg.CreateInbound(ike); err != nil {
		t.Fatalf("CreateInbound ikev2: %v", err)
	}
	mkVpnHostGroup(t, hosts, model.VpnInboundKindIKEv2, ike.Id, "ike-cdn", "ike-cdn.example.com", 0, "gw.example.com")
	l2 := &L2TPService{}
	if server, remoteId := l2.IKEv2ServerFor(ike); server != "ike-cdn.example.com" || remoteId != "gw.example.com" {
		t.Fatalf("IKEv2ServerFor with host = (%q, %q), want (ike-cdn.example.com, gw.example.com)", server, remoteId)
	}

	// OpenConnect: the default inbound's host drives both the per-server
	// profile endpoint and the subscription headline endpoint.
	defOC, err := reg.DefaultInbound(model.VpnInboundKindOpenConnect)
	if err != nil || defOC == nil {
		t.Fatalf("default openconnect inbound: %v", err)
	}
	mkVpnHostGroup(t, hosts, model.VpnInboundKindOpenConnect, defOC.Id, "oc-cdn", "oc-cdn.example.com", 4443, "")
	ocSvc := NewOpenConnectService()
	if h, p := ocSvc.ConnectHostPort(defOC); h != "oc-cdn.example.com" || p != "4443" {
		t.Fatalf("ConnectHostPort with host = %s:%s, want oc-cdn.example.com:4443", h, p)
	}
	if h, p, _ := OpenConnectSubEndpoint(); h != "oc-cdn.example.com" || p != 4443 {
		t.Fatalf("OpenConnectSubEndpoint with host = %s:%d, want oc-cdn.example.com:4443", h, p)
	}

	// L2TP: the headline subscription endpoint follows the L2TP inbound's host.
	defL2, err := reg.DefaultInbound(model.VpnInboundKindL2TP)
	if err != nil || defL2 == nil {
		t.Fatalf("default l2tp inbound: %v", err)
	}
	mkVpnHostGroup(t, hosts, model.VpnInboundKindL2TP, defL2.Id, "l2-cdn", "l2-cdn.example.com", 0, "")
	if h, _ := L2TPSubEndpoint(); h != "l2-cdn.example.com" {
		t.Fatalf("L2TPSubEndpoint with host = %q, want l2-cdn.example.com", h)
	}
}

// TestVpnHostGroupValidationAndIsolation pins the target validation
// (kind must match, OpenVPN must be inbound-scope) and the id-collision
// isolation: Xray-side host queries never see VPN groups and vice versa.
func TestVpnHostGroupValidationAndIsolation(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	reg := NewVpnInboundService()
	hosts := &HostService{}

	ocDef, err := reg.DefaultInbound(model.VpnInboundKindOpenConnect)
	if err != nil || ocDef == nil {
		t.Fatalf("default openconnect inbound: %v", err)
	}
	// A group claiming kind openvpn but pointing at the OpenConnect
	// inbound's id must be rejected (the id alone would silently match
	// some OpenVPN row in other setups — kind is part of the target).
	if _, err := hosts.AddHostGroup(&entity.HostGroup{
		InboundIds: []int{ocDef.Id}, InboundKind: model.VpnInboundKindOpenVPN,
		Remark: "wrong-kind", Hosts: []string{"x.example.com"},
	}); err == nil {
		t.Fatal("host group with mismatched kind/id must be rejected")
	}

	// A module-scope OpenVPN inbound is not a valid host target: the
	// unified subscription surface never serves it.
	mod := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "modscope", Port: 1311, Proto: "udp",
		Subnet: "10.34.0.0/24", Scope: model.VpnScopeModule, Enable: true,
	}
	if err := reg.CreateInbound(mod); err != nil {
		t.Fatalf("CreateInbound module scope: %v", err)
	}
	if _, err := hosts.AddHostGroup(&entity.HostGroup{
		InboundIds: []int{mod.Id}, InboundKind: model.VpnInboundKindOpenVPN,
		Remark: "module-scope", Hosts: []string{"x.example.com"},
	}); err == nil {
		t.Fatal("host group targeting a module-scope OpenVPN inbound must be rejected")
	}

	// Isolation: the OpenVPN default (id N in vpn_inbounds) gets a VPN
	// host; the Xray inbound with the same numeric id must not see it.
	ovpnDef, err := reg.DefaultInbound(model.VpnInboundKindOpenVPN)
	if err != nil || ovpnDef == nil {
		t.Fatalf("default openvpn inbound: %v", err)
	}
	g := mkVpnHostGroup(t, hosts, model.VpnInboundKindOpenVPN, ovpnDef.Id, "iso", "iso.example.com", 0, "")
	if g.InboundKind != model.VpnInboundKindOpenVPN {
		t.Fatalf("group InboundKind = %q, want openvpn", g.InboundKind)
	}
	byInbound, err := hosts.GetHostsByInbound(ovpnDef.Id)
	if err != nil {
		t.Fatalf("GetHostsByInbound: %v", err)
	}
	for _, grp := range byInbound {
		if grp.GroupId == g.GroupId {
			t.Fatal("GetHostsByInbound (Xray semantics) leaked a VPN host group")
		}
	}
	raw, err := hosts.GetRawHosts()
	if err != nil {
		t.Fatalf("GetRawHosts: %v", err)
	}
	for _, h := range raw {
		if h.GroupId == g.GroupId {
			t.Fatal("GetRawHosts leaked a VPN host row")
		}
	}
	// …while the full group list does carry it, kind included.
	all, err := hosts.GetHosts()
	if err != nil {
		t.Fatalf("GetHosts: %v", err)
	}
	found := false
	for _, grp := range all {
		if grp.GroupId == g.GroupId && grp.InboundKind == model.VpnInboundKindOpenVPN {
			found = true
		}
	}
	if !found {
		t.Fatal("GetHosts must include the VPN group with its kind")
	}
}

// TestVpnInboundDeleteCascadesHosts mirrors TestDeleteInboundCascadesHosts
// for the VPN registry, including the collision guard: an Xray-kind host
// row carrying the same numeric inbound_id survives a VPN inbound
// delete, and a VPN host survives an Xray inbound delete.
func TestVpnInboundDeleteCascadesHosts(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	reg := NewVpnInboundService()
	hosts := &HostService{}

	ovpn := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "casc-ovpn", Port: 1312, Proto: "udp",
		Subnet: "10.35.0.0/24", Enable: true,
	}
	if err := reg.CreateInbound(ovpn); err != nil {
		t.Fatalf("CreateInbound: %v", err)
	}
	g := mkVpnHostGroup(t, hosts, model.VpnInboundKindOpenVPN, ovpn.Id, "casc", "casc.example.com", 0, "")

	// An Xray-kind host row with the same numeric inbound_id (the two
	// tables collide by design of the shared hosts table).
	xrayRow := &model.Host{GroupId: "xray-collision", InboundId: ovpn.Id, Address: "xray.example.com"}
	if err := db.Create(xrayRow).Error; err != nil {
		t.Fatalf("create xray collision row: %v", err)
	}

	if err := reg.DeleteInbound(ovpn.Id); err != nil {
		t.Fatalf("DeleteInbound: %v", err)
	}
	if _, err := hosts.GetHostGroup(g.GroupId); err == nil {
		t.Fatal("VPN host group must be cascaded on VPN inbound delete")
	}
	var cnt int64
	if err := db.Model(&model.Host{}).Where("id = ?", xrayRow.Id).Count(&cnt).Error; err != nil || cnt != 1 {
		t.Fatalf("Xray host row sharing the id must survive the VPN delete (cnt=%d, err=%v)", cnt, err)
	}

	// Reverse direction: deleting the Xray inbound whose id equals a VPN
	// inbound's id must not touch the VPN host.
	ovpn2 := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "casc-ovpn2", Port: 1313, Proto: "udp",
		Subnet: "10.36.0.0/24", Enable: true,
	}
	if err := reg.CreateInbound(ovpn2); err != nil {
		t.Fatalf("CreateInbound 2: %v", err)
	}
	g2 := mkVpnHostGroup(t, hosts, model.VpnInboundKindOpenVPN, ovpn2.Id, "casc2", "casc2.example.com", 0, "")
	xrayIb := &model.Inbound{Id: ovpn2.Id, Tag: "casc-xray", Enable: false, Port: 4450, Protocol: model.VLESS, Settings: `{"clients":[]}`}
	if err := db.Create(xrayIb).Error; err != nil {
		t.Fatalf("create xray inbound with colliding id: %v", err)
	}
	inboundSvc := &InboundService{}
	if _, err := inboundSvc.DelInbound(xrayIb.Id); err != nil {
		t.Fatalf("DelInbound: %v", err)
	}
	if _, err := hosts.GetHostGroup(g2.GroupId); err != nil {
		t.Fatalf("VPN host group must survive the Xray inbound delete: %v", err)
	}
}
