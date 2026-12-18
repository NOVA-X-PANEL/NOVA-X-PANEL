package service

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
)

// This file generalises the OpenVPN module from a single hard-coded server
// instance to one daemon instance per VpnInbound (kind=openvpn), following
// the Ovira model studied in OVIRA_STUDY.md §2.1/§7.1: inbounds are
// first-class objects, clients are entitled to inbounds, and profiles can
// merge several compatible inbounds into one all-in-one .ovpn.
//
// Compatibility contract: the DEFAULT inbound keeps the exact legacy
// on-disk layout (server.conf path, CCD dir, management port, systemd
// unit), and every legacy entry point (GetClientConfig, SyncAllCCD,
// QueryManagementSessions, shop-bot API) resolves to it.

// ovpnInboundRuntime is the on-disk / systemd mapping of one inbound.
type ovpnRuntime struct {
	ConfPath   string
	CcdDir     string
	MgmtAddr   string
	MgmtPort   int
	Unit       string // systemd unit name, without the .service suffix
	StatusPath string
	LogPath    string
}

// openVPNModuleRuntimePrefix namespaces every on-disk / systemd name of
// a module-scope inbound ("mod-" + registry name). The legacy OpenVPN
// module section and the unified Inbounds surface run fully separate
// OpenVPN worlds: the module side's daemons, configs, CCD dirs, status
// and log files all carry this prefix, so the two sides can never
// collide on disk even with identical registry names. A future removal
// of the module section can find all of its files by prefix.
const openVPNModuleRuntimePrefix = "mod-"

// ovpnRuntimeName is the on-disk / systemd namespace of one inbound: the
// registry name for inbound-scope rows, the prefixed name for
// module-scope rows.
func ovpnRuntimeName(ib *model.VpnInbound) string {
	if ib == nil {
		return "server"
	}
	if ib.EffectiveScope() == model.VpnScopeModule {
		return openVPNModuleRuntimePrefix + ib.Name
	}
	return ib.Name
}

// openVPNInboundUsesLegacyLayout reports whether the inbound owns the
// historical layout (server.conf, openvpn-server@server, the shared CCD
// dir, management port 7505). Exactly one inbound can: the inbound
// scope's row named "server" — the layout every pre-split install (and
// the startup migration's default) already runs. Module-scope inbounds
// NEVER use it, not even the module scope's own default: they render
// their own prefixed config instead of patching the legacy file.
func openVPNInboundUsesLegacyLayout(ib *model.VpnInbound) bool {
	return ovpnRuntimeName(ib) == "server"
}

// ovpnInboundRuntime maps an inbound to its daemon runtime layout. The
// legacy-layout inbound maps onto the exact historical paths; any other
// inbound gets its own conf, CCD dir, management port (7600+id) and
// template-unit instance, all keyed by its runtime name.
func ovpnInboundRuntime(ib *model.VpnInbound) ovpnRuntime {
	if openVPNInboundUsesLegacyLayout(ib) {
		return ovpnRuntime{
			ConfPath:   defaultServerConf,
			CcdDir:     getCcdDir(),
			MgmtAddr:   getMgmtAddress(),
			MgmtPort:   7505,
			Unit:       "openvpn-server@server",
			StatusPath: "/var/log/openvpn/openvpn-status.log",
			LogPath:    "/var/log/openvpn/openvpn.log",
		}
	}
	rn := ovpnRuntimeName(ib)
	mgmtPort := 7600 + ib.Id
	return ovpnRuntime{
		ConfPath:   filepath.Join(defaultServerDir, rn+".conf"),
		CcdDir:     "/etc/openvpn/ccd-" + rn,
		MgmtAddr:   fmt.Sprintf("127.0.0.1:%d", mgmtPort),
		MgmtPort:   mgmtPort,
		Unit:       "openvpn-server@" + rn,
		StatusPath: "/var/log/openvpn/openvpn-status-" + rn + ".log",
		LogPath:    "/var/log/openvpn/openvpn-" + rn + ".log",
	}
}

// OvpnInboundConfPath exposes one inbound's server config path for the
// controller's config viewer (default inbound → legacy server.conf).
func OvpnInboundConfPath(ib *model.VpnInbound) string {
	return ovpnInboundRuntime(ib).ConfPath
}

// effectiveMgmtAddr applies the test override to the legacy management
// address only; non-default inbound sockets are never overridden.
func effectiveMgmtAddr(addr string) string {
	if addr == mgmtAddress && mgmtAddressOverride != "" {
		return mgmtAddressOverride
	}
	return addr
}

// OvpnInboundSettings is the parsed form of an openvpn inbound's Settings
// JSON: {"authMode":"userpass|certpass|cert","tlsCrypt":bool,
// "extraDirectives":""}.
type OvpnInboundSettings struct {
	AuthMode        string `json:"authMode"`
	TlsCrypt        bool   `json:"tlsCrypt"`
	ExtraDirectives string `json:"extraDirectives"`
}

// ParseOvpnInboundSettings decodes ib.Settings, defaulting the auth mode
// to "userpass" (the legacy module's behaviour) for empty/invalid values.
func ParseOvpnInboundSettings(ib *model.VpnInbound) OvpnInboundSettings {
	st := OvpnInboundSettings{AuthMode: "userpass"}
	if ib == nil || strings.TrimSpace(ib.Settings) == "" {
		return st
	}
	var raw OvpnInboundSettings
	if err := json.Unmarshal([]byte(ib.Settings), &raw); err != nil {
		return st
	}
	st = raw
	switch strings.ToLower(strings.TrimSpace(st.AuthMode)) {
	case "cert":
		st.AuthMode = "cert"
	case "certpass":
		st.AuthMode = "certpass"
	default:
		st.AuthMode = "userpass"
	}
	return st
}

var certPEMRegexp = regexp.MustCompile(`(?s)-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----`)

// openVPNBlockedDirectives are the first tokens an admin-supplied extra
// directive may never start with: they run code, redirect files, or would
// fight the panel-managed parts of the generated config (Ovira applies
// the same safety filter to extra directives, OVIRA_STUDY.md §2.1).
var openVPNBlockedDirectives = map[string]bool{
	"script-security": true, "up": true, "down": true, "plugin": true,
	"management": true, "config": true, "log": true, "log-append": true,
	"status": true, "writepid": true, "daemon": true, "cd": true,
	"chroot": true, "setenv": true, "auth-user-pass-verify": true,
	"client-connect": true, "client-disconnect": true, "learn-address": true,
	"ifconfig": true, "ifconfig-pool": true, "ifconfig-push": true,
	"route": true, "route-up": true, "push": true, "tls-crypt": true,
	"tls-auth": true, "ca": true, "cert": true, "key": true, "dh": true,
	"user": true, "group": true, "dev": true,
	"port": true, "proto": true, "server": true, "server-ipv6": true,
	"verify-client-cert": true, "username-as-common-name": true,
	"auth-user-pass-optional": true,
	"local":                   true,
}

// FilterOpenVPNExtraDirectives line-filters admin extra directives for a
// generated server config. Blank and comment lines pass through; any line
// whose first token is panel-managed or code-executing is dropped and
// reported in rejected.
func FilterOpenVPNExtraDirectives(text string) (clean string, rejected []string) {
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			kept = append(kept, line)
			continue
		}
		first := strings.ToLower(strings.Fields(trimmed)[0])
		if openVPNBlockedDirectives[first] {
			rejected = append(rejected, trimmed)
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n"), rejected
}

// subnetNetworkMask renders a CIDR as the (network, netmask) pair the
// OpenVPN "server" directive wants. Invalid input falls back to the
// legacy 10.8.0.0/24 pair.
func subnetNetworkMask(cidr string) (string, string) {
	_, ipNet, err := net.ParseCIDR(strings.TrimSpace(cidr))
	if err != nil || ipNet == nil || ipNet.IP.To4() == nil {
		return "10.8.0.0", "255.255.255.0"
	}
	mask := net.IP(ipNet.Mask).To4()
	return ipNet.IP.To4().String(), mask.String()
}

func subnetNetmask(cidr string) string {
	_, mask := subnetNetworkMask(cidr)
	return mask
}

// RenderOpenVPNServerConfig renders the server config for a NON-default
// inbound, mirroring the legacy install heredoc directive-for-directive
// (same ciphers, MTU, DNS pushes and hook scripts) with per-inbound
// paths, management socket and auth mode applied.
//
// Auth modes:
//   - cert:     no auth hooks at all — the client certificate alone is
//     the credential, so there is nothing for the verify/connect hooks
//     to check. The hooks are omitted (not merely unused): the connect
//     hook's accounting then does not run for this inbound, and traffic
//     accounting relies on management-interface polling
//     (SyncTrafficAndEnforceLimits), which is always active.
//   - certpass: script-security + auth-user-pass-verify + connect hooks.
//   - userpass: certpass directives + verify-client-cert optional +
//     auth-user-pass-optional. Certificates are verified when
//     presented (so a certificate-only user's CN is trustworthy) but
//     never required: username+password users keep signing in exactly
//     as before, with the verify hook enforcing their password. (The
//     legacy rendering used verify-client-cert none, under which a
//     presented certificate proved nothing.)
//
// username-as-common-name is deliberately NOT rendered (and stays on
// the extra-directives blocklist): it replaces the session's
// common_name with the presented username, and for a certificate-only
// client — who presents no username — the common_name comes out
// EMPTY, so the connect hook keyed on it rejected the session with
// "User '' not in DB" even though the verify hook had accepted the
// certificate. Without the directive the common_name stays the
// certificate CN, which is the panel's identity in every mode:
// client certificates are issued with CN == user name, and the
// verify hook binds any presented username to that CN, so
// username+password sessions are identified exactly as before. A
// certificate-less username+password client reports common_name
// UNDEF and the connect/management layers fall back to the presented
// username, as they already do.
//
// Every mode now emits crl-verify: the
// daemon checks every presented certificate against the CA's published
// revocation list (openVPNCrlPath), which is what makes client deletion
// and certificate replacement actually invalidate old profiles.
// crl-verify is deliberately NOT on the extra-directives blocklist, so
// an owner can still override the CRL path per inbound (extra
// directives are appended last and win).
// NOTE: the rendered server config deliberately emits NO `local`
// directive. RemoteHost is advertise-only: it controls the address
// handed to clients (client config remote / subscription), never the
// daemon's bind address. The daemon therefore binds 0.0.0.0 (all
// interfaces), so tunnel-forwarded connections (e.g. frpc dialling
// 127.0.0.1) and direct connections to the public IP both reach it
// regardless of what RemoteHost is set to. Binding `local` to a
// locally-assigned RemoteHost (the pre-fix behaviour) broke the
// Iran-remote setup: with RemoteHost set to the public IP the daemon
// bound only to that IP and the tunnel path to 127.0.0.1 died.
// This restores the v2.10.14 behaviour (no `local` line).

func RenderOpenVPNServerConfig(ib *model.VpnInbound, settings OvpnInboundSettings) string {
	rt := ovpnInboundRuntime(ib)
	// Server cert/key, ipp and tls-crypt files are keyed by the RUNTIME
	// name, so a module-scope inbound never references (or overwrites)
	// the inbound scope's files of the same registry name.
	name := ovpnRuntimeName(ib)
	port := ib.Port
	if port <= 0 {
		port = 1194
	}
	proto := strings.ToLower(strings.TrimSpace(ib.Proto))
	if proto != "udp" {
		proto = "tcp"
	}
	network, netmask := subnetNetworkMask(ib.Subnet)

	var b strings.Builder
	b.WriteString(openVPNManagedConfigMarker + "\n")
	fmt.Fprintf(&b, "port %d\n", port)
	fmt.Fprintf(&b, "proto %s\n", proto)
	b.WriteString("dev tun\n")
	b.WriteString("topology subnet\n\n")
	b.WriteString("ca /etc/openvpn/server/ca.crt\n")
	fmt.Fprintf(&b, "cert /etc/openvpn/server/%s.crt\n", name)
	fmt.Fprintf(&b, "key /etc/openvpn/server/%s.key\n", name)
	b.WriteString("dh none\n\n")
	fmt.Fprintf(&b, "server %s %s\n", network, netmask)
	fmt.Fprintf(&b, "ifconfig-pool-persist /etc/openvpn/server/ipp-%s.txt\n\n", name)
	b.WriteString("push \"redirect-gateway def1 bypass-dhcp\"\n")
	b.WriteString("push \"dhcp-option DNS 1.1.1.1\"\n")
	b.WriteString("push \"dhcp-option DNS 8.8.8.8\"\n\n")
	b.WriteString("keepalive 10 60\n")
	b.WriteString("data-ciphers AES-256-GCM:AES-128-GCM:AES-256-CBC:AES-128-CBC\n")
	b.WriteString("cipher AES-256-GCM\n")
	b.WriteString("auth SHA256\n\n")
	b.WriteString("tun-mtu 1400\n")
	b.WriteString("mssfix 1240\n")
	b.WriteString("sndbuf 524288\n")
	b.WriteString("rcvbuf 524288\n")
	b.WriteString("push \"sndbuf 524288\"\n")
	b.WriteString("push \"rcvbuf 524288\"\n")
	b.WriteString("push \"mssfix 1240\"\n")
	b.WriteString("tcp-nodelay\n\n")
	b.WriteString("persist-key\n")
	b.WriteString("persist-tun\n")
	fmt.Fprintf(&b, "status %s 10\n", rt.StatusPath)
	b.WriteString("status-version 2\n")
	fmt.Fprintf(&b, "log-append %s\n", rt.LogPath)
	// verb 1: errors and connect/disconnect notices still land, but
	// the routine TLS chatter of verb 3 no longer feeds an unbounded
	// log (F1 — a dead-TUN error loop once grew one log to 5.2 GB and
	// filled the disk). Accounting comes from management polling, not
	// this file; rotation/capping lives in openvpn_logs.go.
	b.WriteString("verb 1\n")
	fmt.Fprintf(&b, "management 127.0.0.1 %d\n", rt.MgmtPort)
	b.WriteString("duplicate-cn\n")
	fmt.Fprintf(&b, "client-config-dir %s\n", rt.CcdDir)

	switch settings.AuthMode {
	case "cert":
		// No auth hooks in cert mode: the certificate is the only
		// credential, so there is no password to verify and the
		// connect hook's checks are subsumed by CCD disable files.
		// Accounting for this inbound relies on mgmt polling.
		b.WriteString("# auth mode: cert (no auth hooks; accounting via management polling)\n")
		fmt.Fprintf(&b, "crl-verify %s\n", openVPNCrlPath)
	case "certpass":
		b.WriteString("script-security 2\n")
		b.WriteString("auth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file\n")
		b.WriteString("client-connect /usr/local/x-ui/bin/openvpn-auth.py\n")
		b.WriteString("client-disconnect /usr/local/x-ui/bin/openvpn-auth.py\n")
		fmt.Fprintf(&b, "crl-verify %s\n", openVPNCrlPath)
	default: // userpass
		b.WriteString("script-security 2\n")
		b.WriteString("auth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file\n")
		b.WriteString("client-connect /usr/local/x-ui/bin/openvpn-auth.py\n")
		b.WriteString("client-disconnect /usr/local/x-ui/bin/openvpn-auth.py\n")
		b.WriteString("verify-client-cert optional\n")
		b.WriteString("auth-user-pass-optional\n")
		fmt.Fprintf(&b, "crl-verify %s\n", openVPNCrlPath)
	}

	if settings.TlsCrypt {
		fmt.Fprintf(&b, "tls-crypt /etc/openvpn/server/%s-tls.key\n", name)
	}

	if clean, _ := FilterOpenVPNExtraDirectives(settings.ExtraDirectives); strings.TrimSpace(clean) != "" {
		b.WriteString(strings.TrimRight(clean, "\n") + "\n")
	}
	return b.String()
}

// ValidateOpenVPNStaticIp checks that ip is a usable static tunnel
// address for subnetCIDR: inside the subnet, not the network, broadcast
// or server (first host) address, and within the TOP QUARTER of the
// subnet's host range — the range reserved for pinned clients so static
// assignments can never collide with the dynamic pool (Ovira §2.1).
func ValidateOpenVPNStaticIp(ipStr, subnetCIDR string) error {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil || ip.To4() == nil {
		return fmt.Errorf("invalid IP address %q", ipStr)
	}
	_, ipNet, err := net.ParseCIDR(strings.TrimSpace(subnetCIDR))
	if err != nil || ipNet == nil || ipNet.IP.To4() == nil {
		return fmt.Errorf("invalid subnet %q", subnetCIDR)
	}
	ipU := binary.BigEndian.Uint32(ip.To4())
	netU := binary.BigEndian.Uint32(ipNet.IP.To4())
	maskU := binary.BigEndian.Uint32(net.IP(ipNet.Mask).To4())
	broadcastU := netU | ^maskU
	if ipU&maskU != netU {
		return fmt.Errorf("static IP %s is outside subnet %s", ipStr, subnetCIDR)
	}
	if ipU == netU {
		return fmt.Errorf("static IP %s is the subnet network address", ipStr)
	}
	if ipU == broadcastU {
		return fmt.Errorf("static IP %s is the subnet broadcast address", ipStr)
	}
	if ipU == netU+1 {
		return fmt.Errorf("static IP %s is the server address", ipStr)
	}
	hosts := broadcastU - netU - 1 // usable host count
	offset := ipU - netU           // 1..hosts for usable hosts
	// Top quarter: offset must lie strictly above the 3/4 mark.
	if offset*4 <= hosts*3 {
		return fmt.Errorf("static IP %s is outside the reserved top quarter of %s", ipStr, subnetCIDR)
	}
	return nil
}

// NormalizeInboundIdsInput converts a client form's inboundIds value —
// either a JSON array string ("[1,2]") or a comma list ("1,2") — into
// the stored model.FormatInboundIds form.
func NormalizeInboundIdsInput(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if strings.HasPrefix(raw, "[") {
		return model.FormatInboundIds(model.ParseInboundIds(raw)), nil
	}
	var ids []int
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n <= 0 {
			return "", fmt.Errorf("invalid inbound id %q", part)
		}
		ids = append(ids, n)
	}
	return model.FormatInboundIds(ids), nil
}

// --- inbound registry helpers (service-local) ----------------------------

func (s *OpenVPNService) listOpenVPNInbounds() []model.VpnInbound {
	return s.listOpenVPNInboundsScoped("")
}

// listOpenVPNInboundsScoped returns the OpenVPN registry rows of ONE
// surface scope (see model.VpnScopeInbound / model.VpnScopeModule). An
// empty scope returns every row (infrastructure callers that iterate
// the whole deployment, e.g. the daemon sync and session polling).
func (s *OpenVPNService) listOpenVPNInboundsScoped(scope string) []model.VpnInbound {
	if database.GetDB() == nil {
		return nil
	}
	inbounds, err := NewVpnInboundService().ListInboundsScoped(model.VpnInboundKindOpenVPN, scope)
	if err != nil {
		return nil
	}
	return inbounds
}

// defaultOpenVPNInbound returns the default of the surface the legacy
// code paths belong to: the MODULE scope's default when the module side
// has been bootstrapped, otherwise the inbound scope's (the only one a
// pre-split install has). Per-user/per-surface code must use
// defaultOpenVPNInboundForScope instead — this helper exists for the
// legacy settings-driven paths (GetSettings/GetClientConfig) whose
// behaviour predates the split.
func (s *OpenVPNService) defaultOpenVPNInbound() *model.VpnInbound {
	if ib := s.defaultOpenVPNInboundForScope(model.VpnScopeModule); ib != nil {
		return ib
	}
	return s.defaultOpenVPNInboundForScope(model.VpnScopeInbound)
}

// defaultOpenVPNInboundForScope returns one scope's default inbound, or
// nil when that scope has none.
func (s *OpenVPNService) defaultOpenVPNInboundForScope(scope string) *model.VpnInbound {
	if database.GetDB() == nil {
		return nil
	}
	ib, err := NewVpnInboundService().DefaultInboundScoped(model.VpnInboundKindOpenVPN, scope)
	if err != nil {
		return nil
	}
	return ib
}

// EnsureModuleDefaultInbound is the exported form of
// ensureModuleDefaultInbound for the module-surface controllers.
func (s *OpenVPNService) EnsureModuleDefaultInbound() (*model.VpnInbound, error) {
	return s.ensureModuleDefaultInbound()
}

// openvpnModuleBootstrappedSetting is the settings-table marker that
// records "the OpenVPN module surface has been initialised at least
// once". It is what separates a genuinely fresh panel (no module
// default yet — bootstrap one) from a panel whose admin deliberately
// deleted the module scope's last inbound (bootstrap must NOT undo
// that delete by silently recreating the row on the next list, status
// or client call — every one of those paths funnels through
// ensureModuleDefaultInbound).
const openvpnModuleBootstrappedSetting = "openvpn_module_bootstrapped"

// moduleBootstrapped reports whether the marker is persisted.
func moduleBootstrapped() bool {
	return getOpenVPNSetting(openvpnModuleBootstrappedSetting, "") == "1"
}

// markModuleBootstrapped persists the marker (best effort: losing it
// only means a later ensure re-checks the registry, which is safe).
func markModuleBootstrapped() {
	_ = setOpenVPNSetting(openvpnModuleBootstrappedSetting, "1")
}

// OvpnInboundUsesLegacyLayout reports whether the inbound owns the
// historical on-disk layout (see openVPNInboundUsesLegacyLayout).
func OvpnInboundUsesLegacyLayout(ib *model.VpnInbound) bool {
	return openVPNInboundUsesLegacyLayout(ib)
}

// ensureModuleDefaultInbound returns the MODULE scope's default OpenVPN
// inbound, bootstrapping it on first use of the module surface. The
// bootstrap only ever runs on a genuinely fresh module surface: once
// the surface has been initialised (the openvpn_module_bootstrapped
// marker is persisted — at bootstrap time, whenever an existing
// default is observed, and whenever a module row is deleted), a
// missing default means an admin deleted the last module inbound, and
// the bootstrap stays out of the way instead of resurrecting it. The
// module side starts from its own fresh scope after the split: the
// bootstrap NEVER adopts, renames or re-scopes an inbound-scope row.
// The new default mirrors the module's saved settings (the same values
// the startup migration uses for the inbound scope's default). When its
// port is already served by an enabled inbound (on a split install the
// inbound scope's "server" owns 1194), the module default is created
// DISABLED — the row and its runtime namespace exist, but no daemon is
// started against the other surface's port; the admin can move it to a
// free port from the module section's inbound editor and enable it.
func (s *OpenVPNService) ensureModuleDefaultInbound() (*model.VpnInbound, error) {
	db := database.GetDB()
	if db == nil {
		return nil, nil
	}
	svc := NewVpnInboundService()
	if def, err := svc.DefaultInboundScoped(model.VpnInboundKindOpenVPN, model.VpnScopeModule); err == nil && def != nil {
		// A module default exists, so the surface was initialised at
		// some point (possibly by an older build that had no marker):
		// record it, so a later delete of the last module inbound is
		// not silently undone by the bootstrap below.
		markModuleBootstrapped()
		return def, nil
	}
	if moduleBootstrapped() {
		// Initialised before, but no module default exists now: an
		// admin deleted the module scope's last inbound on purpose.
		// Stay deleted — explicit inbound creation still works and
		// becomes the scope's default (CreateInbound promotes the
		// first row of a scope).
		return nil, nil
	}
	name := "server"
	if _, err := svc.GetInboundByName(model.VpnInboundKindOpenVPN, "server"); err == nil {
		name = "module"
		if _, err := svc.GetInboundByName(model.VpnInboundKindOpenVPN, name); err == nil {
			// Both candidate names are taken (by the other scope): the
			// module default cannot be named safely, so do not create
			// one — module creates with an explicit entitlement still
			// work, and the admin can free a name from the module UI.
			return nil, nil
		}
	}
	port, _ := strconv.Atoi(getOpenVPNSetting("openvpn_server_port", "1194"))
	if port <= 0 {
		port = 1194
	}
	proto := strings.ToLower(strings.TrimSpace(getOpenVPNSetting("openvpn_proto", "tcp")))
	if proto != "udp" {
		proto = "tcp"
	}
	remotePort, _ := strconv.Atoi(getOpenVPNSetting("openvpn_remote_port", "0"))
	settingsJSON, _ := json.Marshal(map[string]any{
		"authMode":        "userpass",
		"tlsCrypt":        false,
		"extraDirectives": "",
	})
	ib := &model.VpnInbound{
		Kind:       model.VpnInboundKindOpenVPN,
		Name:       name,
		Remark:     "Default",
		Port:       port,
		Proto:      proto,
		RemoteHost: getOpenVPNSetting("openvpn_remote_host", ""),
		RemotePort: remotePort,
		Settings:   string(settingsJSON),
		Enable:     true,
		Scope:      model.VpnScopeModule,
	}
	// Port safety: never auto-start a daemon on a port an enabled
	// inbound (of either scope) already serves.
	startEnabled := true
	for _, other := range s.listOpenVPNInbounds() {
		if other.Enable && other.Port == ib.Port &&
			strings.EqualFold(other.Proto, ib.Proto) {
			startEnabled = false
			break
		}
	}
	if err := svc.CreateInbound(ib); err != nil {
		return nil, err
	}
	markModuleBootstrapped()
	if !startEnabled {
		// The enable column carries a `default:true` tag, so GORM
		// omits a false value on insert — persist the disabled state
		// with an explicit update.
		if err := db.Model(&model.VpnInbound{}).Where("id = ?", ib.Id).
			Update("enable", false).Error; err != nil {
			return nil, err
		}
		ib.Enable = false
	}
	return ib, nil
}

// mgmtAddrsForScope returns the management addresses of one surface
// scope's inbounds (empty when that scope has no inbounds).
func (s *OpenVPNService) mgmtAddrsForScope(scope string) []string {
	inbounds := s.listOpenVPNInboundsScoped(scope)
	seen := map[string]bool{}
	var out []string
	for i := range inbounds {
		addr := ovpnInboundRuntime(&inbounds[i]).MgmtAddr
		if !seen[addr] {
			seen[addr] = true
			out = append(out, addr)
		}
	}
	return out
}

// allMgmtAddrs returns the management address of every openvpn inbound,
// or just the legacy address when the registry is unavailable.
func (s *OpenVPNService) allMgmtAddrs() []string {
	inbounds := s.listOpenVPNInbounds()
	if len(inbounds) == 0 {
		return []string{getMgmtAddress()}
	}
	seen := map[string]bool{}
	var out []string
	for i := range inbounds {
		addr := ovpnInboundRuntime(&inbounds[i]).MgmtAddr
		if !seen[addr] {
			seen[addr] = true
			out = append(out, addr)
		}
	}
	return out
}

// pollInboundSessions polls each management address once with query
// and returns the combined sessions plus the addresses that failed to
// answer. Callers that prune stored session state need the failure
// list: a snapshot that does not cover an inbound says nothing about
// that inbound's sessions.
func pollInboundSessions(addrs []string, query func(string) ([]OpenVPNLiveSession, error)) (sessions []OpenVPNLiveSession, failed []string) {
	for _, addr := range addrs {
		got, err := query(addr)
		if err != nil {
			failed = append(failed, addr)
			continue
		}
		sessions = append(sessions, got...)
	}
	return sessions, failed
}

// aggregateSessions polls every inbound's management socket once and
// returns the combined session list (per-inbound failures are skipped:
// a stopped inbound simply has no sessions).
func (s *OpenVPNService) aggregateSessions() []OpenVPNLiveSession {
	sessions, _ := pollInboundSessions(s.allMgmtAddrs(), s.QueryManagementSessionsFor)
	return sessions
}

// mgmtAddrCoverage returns every management address to poll plus the
// subset whose silence makes a snapshot partial: the addresses of
// ENABLED inbounds only. A disabled inbound's daemon is stopped by the
// panel itself, so it has no live sessions and its permanent silence
// must not block pruning — otherwise one disabled inbound freezes
// session pruning for the whole deployment and dead session rows (e.g.
// from failed negotiations) are never removed. When several inbounds
// share one address, the address is required if ANY of them is enabled.
func (s *OpenVPNService) mgmtAddrCoverage() (addrs []string, required map[string]bool) {
	required = map[string]bool{}
	inbounds := s.listOpenVPNInbounds()
	if len(inbounds) == 0 {
		addr := getMgmtAddress()
		return []string{addr}, map[string]bool{addr: true}
	}
	seen := map[string]bool{}
	for i := range inbounds {
		addr := ovpnInboundRuntime(&inbounds[i]).MgmtAddr
		if !seen[addr] {
			seen[addr] = true
			addrs = append(addrs, addr)
		}
		if inbounds[i].Enable {
			required[addr] = true
		}
	}
	return addrs, required
}

// coverageComplete reports whether a poll's failures leave the snapshot
// complete: only the silence of a REQUIRED address (an enabled
// inbound's daemon) makes it partial.
func coverageComplete(failed []string, required map[string]bool) bool {
	for _, addr := range failed {
		if required[addr] {
			return false
		}
	}
	return true
}

// aggregateSessionsWithCoverage is aggregateSessions plus a coverage
// verdict: complete is true only when every ENABLED inbound's daemon
// answered, i.e. the snapshot describes the whole live deployment and
// stored sessions missing from it have genuinely ended. When an enabled
// daemon fails to answer, the snapshot is partial and must not drive
// pruning (the missing inbound's sessions would be deleted and their
// full counters re-credited on the next successful poll — double
// counting). A disabled inbound never blocks completeness: its daemon
// is stopped by design, so sessions stored for it are stale by
// definition and prune normally.
func (s *OpenVPNService) aggregateSessionsWithCoverage() (sessions []OpenVPNLiveSession, complete bool) {
	addrs, required := s.mgmtAddrCoverage()
	sessions, failed := pollInboundSessions(addrs, s.QueryManagementSessionsFor)
	return sessions, coverageComplete(failed, required)
}

// sessionsByMgmt polls every inbound and keeps the per-inbound grouping
// (needed to kill a session on the socket it actually lives on).
func (s *OpenVPNService) sessionsByMgmt() map[string][]OpenVPNLiveSession {
	out := map[string][]OpenVPNLiveSession{}
	for _, addr := range s.allMgmtAddrs() {
		sessions, err := s.QueryManagementSessionsFor(addr)
		if err != nil {
			continue
		}
		out[addr] = sessions
	}
	return out
}

// QueryManagementSessionsFor reads live sessions from one management
// socket address.
func (s *OpenVPNService) QueryManagementSessionsFor(mgmtAddr string) ([]OpenVPNLiveSession, error) {
	return s.queryManagementSessionsAt(mgmtAddr)
}

// entitledMgmtAddrs resolves the management addresses a client may be
// connected on: every entitled inbound's socket, or the legacy socket
// when the registry/user is unavailable.
func (s *OpenVPNService) entitledMgmtAddrs(name string) []string {
	db := database.GetDB()
	if db == nil {
		return []string{getMgmtAddress()}
	}
	var user model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return []string{getMgmtAddress()}
	}
	// Only the user's OWN scope's inbounds can carry their sessions.
	inbounds := s.listOpenVPNInboundsScoped(user.EffectiveScope())
	if len(inbounds) == 0 {
		return []string{getMgmtAddress()}
	}
	seen := map[string]bool{}
	var out []string
	for i := range inbounds {
		ib := &inbounds[i]
		if !UserEntitledTo(user.InboundIds, ib, inbounds) {
			continue
		}
		addr := ovpnInboundRuntime(ib).MgmtAddr
		if !seen[addr] {
			seen[addr] = true
			out = append(out, addr)
		}
	}
	if len(out) == 0 {
		return []string{getMgmtAddress()}
	}
	return out
}

// killClientAt issues kill commands for name on one management socket.
func (s *OpenVPNService) killClientAt(mgmtAddr, name string, sessions []OpenVPNLiveSession) error {
	conn, err := net.DialTimeout("tcp", effectiveMgmtAddr(mgmtAddr), 1*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	reader := bufio.NewReader(conn)
	_, _ = reader.ReadString('\n') // banner
	_, _ = fmt.Fprintf(conn, "kill %s\n", name)
	for _, sess := range sessions {
		if strings.EqualFold(sess.CommonName, name) && sess.RealAddress != "" {
			_, _ = fmt.Fprintf(conn, "kill %s\n", sess.RealAddress)
		}
	}
	return nil
}

// --- CCD per inbound ------------------------------------------------------

// writeCCDEntry writes (or removes) one client's CCD file in one
// inbound's CCD dir: blocked → "disable"; else a valid static IP →
// ifconfig-push; else no file (dynamic pool address).
func writeCCDEntry(rt ovpnRuntime, subnet, name string, blocked bool, staticIp string) error {
	if err := os.MkdirAll(rt.CcdDir, 0755); err != nil {
		return err
	}
	ccdPath := filepath.Join(rt.CcdDir, name)
	if blocked {
		return os.WriteFile(ccdPath, []byte("disable\n"), 0644)
	}
	if staticIp = strings.TrimSpace(staticIp); staticIp != "" &&
		ValidateOpenVPNStaticIp(staticIp, subnet) == nil {
		content := fmt.Sprintf("ifconfig-push %s %s\n", staticIp, subnetNetmask(subnet))
		return os.WriteFile(ccdPath, []byte(content), 0644)
	}
	_ = os.Remove(ccdPath)
	return nil
}

// openVPNUserBlocked recomputes the legacy blocked predicate for a user
// (disabled / expired / over quota / owning-admin over quota / combined
// cross-module block).
func openVPNUserBlocked(u *model.OpenVPNUser, adminLimitMap map[int]bool, nowMs int64) bool {
	totalUsed := u.Up + u.Down
	isExpired := u.ExpiryTime > 0 && nowMs >= u.ExpiryTime
	isTrafficExceeded := u.TotalGB > 0 && totalUsed >= (u.TotalGB*1024*1024*1024)
	isAdminExceeded := u.OwnerAdminId > 0 && adminLimitMap[u.OwnerAdminId]
	return !u.Enable || isExpired || isTrafficExceeded || isAdminExceeded || u.CombinedBlock
}

// syncCCDForUser rewrites one user's CCD entries across every inbound:
// entitled inbounds get the current entry, all others get any stale
// entry removed. Write failures are returned (first one wins): the CCD
// entry is what blocks a client or pins its static IP, so a failed write
// must not be hidden behind a successful-looking sync. Stale-entry
// removal stays best-effort (removing an absent file is the goal state).
func (s *OpenVPNService) syncCCDForUser(u *model.OpenVPNUser, inbounds []model.VpnInbound, blocked bool) error {
	var firstErr error
	for i := range inbounds {
		ib := &inbounds[i]
		rt := ovpnInboundRuntime(ib)
		if UserEntitledTo(u.InboundIds, ib, inbounds) {
			if err := writeCCDEntry(rt, ib.Subnet, u.Name, blocked, u.StaticIp); err != nil && firstErr == nil {
				firstErr = err
			}
		} else {
			_ = os.Remove(filepath.Join(rt.CcdDir, u.Name))
		}
	}
	return firstErr
}

// --- inbound lifecycle ----------------------------------------------------

// SyncOpenVPNInbound materialises one inbound's daemon instance. A
// DISABLED inbound materialises nothing: its unit is stopped and
// disabled instead (see the branch at the top of the function). The
// legacy-layout inbound (the inbound scope's "server") keeps the legacy
// path: EnsureNAT-style patching of the live server.conf plus a CCD
// sync — that server.conf is NEVER wholesale-rewritten. Every other
// inbound — including the MODULE scope's default — gets its own server
// cert from the shared CA, rendered config, CCD dir, NAT rule and unit,
// all under its runtime name, so syncing one surface's inbound can
// never rewrite the other surface's daemon files.
func (s *OpenVPNService) SyncOpenVPNInbound(ib *model.VpnInbound) error {
	if ib == nil {
		return errors.New("inbound is nil")
	}
	rt := ovpnInboundRuntime(ib)
	if err := requirePanelOpenVPNConfigOrAbsent(rt.ConfPath); err != nil {
		return err
	}
	// A disabled inbound's daemon must be DOWN — per-port, exactly like
	// an Xray inbound: stopping the unit drops its live connections and
	// closes its port while sibling inbounds keep serving theirs. This
	// branch sits ahead of BOTH materialisation paths (the legacy
	// layout and the per-inbound render): a disabled inbound gets no
	// config re-render, no NAT patching and no CCD push — just the
	// stop. Every sync entry point (update endpoint, unified toggle,
	// SaveSettings) funnels through here, and because the stop is a
	// `systemctl disable`, the unit also stays down across daemon and
	// panel restarts until an enabled sync starts it again.
	if !ib.Enable {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := s.execPrivileged(ctx, "systemctl", "disable", "--now", rt.Unit+".service"); err != nil {
			return fmt.Errorf("failed to stop %s: %w", rt.Unit, err)
		}
		return nil
	}
	if openVPNInboundUsesLegacyLayout(ib) {
		s.EnsureNAT()
		// CRL convergence for existing deployments: the legacy
		// default config is only written at install time, so publish
		// the CRL (covering any certificates revoked before CRL
		// support existed) and patch the config to verify against
		// it. The directive takes effect at the daemon's next start;
		// CRL regenerations after future revokes apply live. These
		// are side syncs — failures are logged loudly (and retried by
		// the next sync), not hidden behind the CCD result.
		func() {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if err := s.ensureOpenVPNCRL(ctx); err != nil {
				logger.Errorf("openvpn: ensure CRL for default inbound: %v", err)
			}
		}()
		for _, confPath := range []string{defaultServerConf, "/etc/openvpn/server.conf"} {
			owned, err := isPanelOpenVPNConfig(confPath)
			if err != nil || !owned {
				continue
			}
			if err := ensureOpenVPNCRLDirective(confPath); err != nil {
				logger.Errorf("openvpn: add crl-verify to %s: %v", confPath, err)
			}
		}
		return s.SyncAllCCD()
	}
	settings := ParseOvpnInboundSettings(ib)

	if err := s.deployAuthHooks(); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := os.MkdirAll(defaultServerDir, 0755); err != nil {
		return err
	}
	if err := os.MkdirAll(rt.CcdDir, 0755); err != nil {
		return err
	}
	if err := os.MkdirAll("/var/log/openvpn", 0755); err != nil {
		return err
	}

	// Issue this inbound's server certificate from the existing CA,
	// reusing the openssl issuance approach AddClient uses as fallback.
	// Cert/key files are keyed by the RUNTIME name: a module-scope
	// inbound never reuses or overwrites the inbound scope's files.
	rn := ovpnRuntimeName(ib)
	crtPath := filepath.Join(defaultServerDir, rn+".crt")
	keyPath := filepath.Join(defaultServerDir, rn+".key")
	if _, err := os.Stat(crtPath); err != nil {
		script := fmt.Sprintf(`
openssl req -new -nodes -newkey rsa:2048 \
    -keyout %[2]s \
    -out /tmp/%[1]s.csr -subj "/CN=%[1]s" >/dev/null 2>&1
cat << 'EOF_EXT' > /tmp/%[1]s.ext
basicConstraints = CA:FALSE
keyUsage = digitalSignature, keyEncipherment
extendedKeyUsage = serverAuth
subjectAltName = DNS:%[1]s
EOF_EXT
openssl x509 -req -in /tmp/%[1]s.csr \
    -CA /etc/openvpn/server/ca.crt -CAkey /etc/openvpn/server/ca.key \
    -CAcreateserial -out %[3]s -days 3650 -extfile /tmp/%[1]s.ext >/dev/null 2>&1
rm -f /tmp/%[1]s.csr /tmp/%[1]s.ext
`, rn, keyPath, crtPath)
		if out, err := s.execPrivilegedBash(ctx, script); err != nil {
			return fmt.Errorf("failed to issue server certificate for inbound %q: %v (%s)", ib.Name, err, strings.TrimSpace(string(out)))
		}
		if _, err := os.Stat(crtPath); err != nil {
			return fmt.Errorf("server certificate for inbound %q was not generated", ib.Name)
		}
	}

	if settings.TlsCrypt {
		tlsKeyPath := filepath.Join(defaultServerDir, rn+"-tls.key")
		if _, err := os.Stat(tlsKeyPath); err != nil {
			if out, err := s.execPrivileged(ctx, "openvpn", "--genkey", "secret", tlsKeyPath); err != nil {
				return fmt.Errorf("failed to generate tls-crypt key for inbound %q: %v (%s)", ib.Name, err, strings.TrimSpace(string(out)))
			}
		}
	}

	// Every rendered config now references the CRL file (userpass
	// included, since fixed13), and the daemon refuses to start when
	// it is missing — publish it before the config lands. A generation
	// failure fails the sync rather than leaving a config that would
	// take the daemon down. ensureOpenVPNCRL generates a valid,
	// initially empty CRL for PKIs that predate CRL support, so the
	// file's presence is guaranteed by this same path for every mode.
	if err := s.ensureOpenVPNCRL(ctx); err != nil {
		return fmt.Errorf("failed to publish CRL for inbound %q: %w", ib.Name, err)
	}

	if err := os.WriteFile(rt.ConfPath, []byte(RenderOpenVPNServerConfig(ib, settings)), 0644); err != nil {
		return err
	}

	// Every rendered daemon config logs into /var/log/openvpn/; keep
	// the rotation config in step so a runaway daemon cannot fill the
	// disk again (F1). Best-effort: a failure here never fails the sync.
	ensureOpenVPNLogrotate()

	if ib.Subnet != "" {
		ensureModuleNAT(ib.Subnet)
	}

	if _, err := s.execPrivileged(ctx, "systemctl", "enable", "--now", rt.Unit+".service"); err != nil {
		// The unit may still have started; surface the failure.
		return fmt.Errorf("failed to enable/start %s: %w", rt.Unit, err)
	}
	return s.SyncAllCCD()
}

// RemoveOpenVPNInbound tears down one inbound's daemon instance:
// stop+disable the unit, delete its config and CCD dir. PKI material
// (server cert/key, tls-crypt key) is deliberately left in place so a
// re-created inbound of the same name reuses it.
//
// The only caller is the delete controller, which removes the registry
// row FIRST (VpnInboundService.DeleteInbound — promoting a successor
// when the row was a default), so this accepts default and
// legacy-layout rows alike: teardown is driven entirely by the runtime
// struct, which is name-based — the legacy layout belongs to whichever
// row is named "server" when teardown runs, and a promoted successor
// renders its own per-inbound layout rather than inheriting this one.
func (s *OpenVPNService) RemoveOpenVPNInbound(ib *model.VpnInbound) error {
	if ib == nil {
		return errors.New("inbound is nil")
	}
	rt := ovpnInboundRuntime(ib)
	if err := requirePanelOpenVPNConfigOrAbsent(rt.ConfPath); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = s.execPrivileged(ctx, "systemctl", "disable", "--now", rt.Unit+".service")
	_ = os.Remove(rt.ConfPath)
	_ = os.RemoveAll(rt.CcdDir)
	return nil
}

// --- daemon reconciliation -------------------------------------------------

// ovpnDaemonReconcileAction is one step of the daemon reconciliation
// plan: a daemon whose config file exists in the server dir but whose
// registry row is disabled (stop only — its files stay in place for
// re-enable) or gone entirely (orphan — stop, and remove the generated
// config and CCD dir). UnitOnly marks an action for an enabled
// openvpn-server@* unit with NO config file on disk (e.g. a row
// deleted while its unit stayed enabled): stop+disable only, there is
// nothing to remove.
type ovpnDaemonReconcileAction struct {
	RuntimeName string
	Unit        string // systemd unit name, without the .service suffix
	ConfPath    string
	CcdDir      string
	Orphan      bool
	UnitOnly    bool
}

// planOpenVPNDaemonReconcile is the pure core of
// ReconcileOpenVPNDaemons: registry rows × the runtime names present
// as config files in the server dir × the runtime names of enabled
// openvpn-server@* units → the actions needed to align the daemons
// with the registry. Enabled inbounds never appear in the plan.
func planOpenVPNDaemonReconcile(inbounds []model.VpnInbound, confRuntimeNames []string, enabledUnitRuntimeNames []string, serverDir string) []ovpnDaemonReconcileAction {
	byRuntime := make(map[string]*model.VpnInbound, len(inbounds))
	for i := range inbounds {
		byRuntime[ovpnRuntimeName(&inbounds[i])] = &inbounds[i]
	}
	var actions []ovpnDaemonReconcileAction
	covered := make(map[string]bool)
	for _, rn := range confRuntimeNames {
		ccdDir := "/etc/openvpn/ccd-" + rn
		if rn == "server" {
			ccdDir = getCcdDir()
		}
		action := ovpnDaemonReconcileAction{
			RuntimeName: rn,
			Unit:        "openvpn-server@" + rn,
			ConfPath:    filepath.Join(serverDir, rn+".conf"),
			CcdDir:      ccdDir,
		}
		ib, ok := byRuntime[rn]
		switch {
		case !ok:
			action.Orphan = true
			actions = append(actions, action)
		case !ib.Enable:
			actions = append(actions, action)
		}
		if action.Orphan || (ok && !ib.Enable) {
			covered[rn] = true
		}
	}
	// An enabled unit with no config file is invisible to the pass
	// above, yet it still serves: a row deleted while its unit stayed
	// enabled leaves a crash-looping instance (openvpn-server@open on
	// Turkey: restart counter 83+, no open.conf). Stop+disable those
	// units too — and a unit of a DISABLED row, whose conf was already
	// removed. Enabled inbounds are never touched.
	for _, rn := range enabledUnitRuntimeNames {
		if covered[rn] {
			continue
		}
		ib, ok := byRuntime[rn]
		if ok && ib.Enable {
			continue
		}
		actions = append(actions, ovpnDaemonReconcileAction{
			RuntimeName: rn,
			Unit:        "openvpn-server@" + rn,
			Orphan:      !ok,
			UnitOnly:    true,
		})
		covered[rn] = true
	}
	return actions
}

// parseOpenVPNServerUnitsListUnits extracts the runtime names of
// openvpn-server@* instances from `systemctl list-units --all
// 'openvpn-server@*.service'` output (one unit per line, first field
// the unit name, any load/active state). Unlike list-unit-files, the
// loaded-units listing DOES show instances — including ones that are
// loaded but not enabled (started by hand) — so this is the half of
// discovery that sees what is actually running. The template
// (openvpn-server@.service, empty runtime name) never matches. Pure —
// unit tested.
func parseOpenVPNServerUnitsListUnits(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		name := strings.TrimSpace(fields[0])
		if !strings.HasPrefix(name, "openvpn-server@") || !strings.HasSuffix(name, ".service") {
			continue
		}
		rn := strings.TrimSuffix(strings.TrimPrefix(name, "openvpn-server@"), ".service")
		if rn != "" {
			names = append(names, rn)
		}
	}
	return names
}

// parseOpenVPNServerUnitsWantsDir extracts the runtime names of
// openvpn-server@* units from the file names present in
// /etc/systemd/system/multi-user.target.wants (the enabled set: a
// symlink there means the instance starts at boot, whether or not it
// is currently loaded). Pure — unit tested.
func parseOpenVPNServerUnitsWantsDir(fileNames []string) []string {
	var names []string
	for _, name := range fileNames {
		if !strings.HasPrefix(name, "openvpn-server@") || !strings.HasSuffix(name, ".service") {
			continue
		}
		rn := strings.TrimSuffix(strings.TrimPrefix(name, "openvpn-server@"), ".service")
		if rn != "" {
			names = append(names, rn)
		}
	}
	return names
}

// discoverOpenVPNServerUnits merges the two discovery sources (loaded
// instances + enabled symlinks), deduplicated, order preserved.
func discoverOpenVPNServerUnits(listUnitsOut string, wantsDirNames []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, rn := range append(parseOpenVPNServerUnitsListUnits(listUnitsOut), parseOpenVPNServerUnitsWantsDir(wantsDirNames)...) {
		if !seen[rn] {
			seen[rn] = true
			out = append(out, rn)
		}
	}
	return out
}

// ReconcileOpenVPNDaemons aligns the on-disk OpenVPN daemons with the
// registry. A DB restore swaps ONLY the database: daemons materialised
// after the backup was taken keep running with their ports listening
// for inbounds the restored registry has never heard of (orphans),
// and a disabled inbound whose unit was left enabled keeps serving.
// This pass — run at startup and after every DB import — stops and
// disables both kinds, and removes an orphan's generated config and
// CCD dir so its port stays closed. It also stops enabled
// openvpn-server@* units whose config file is gone (a row deleted
// while its unit stayed enabled) and the duplicate legacy openvpn@server
// instance, which reads the same server.conf the panel serves as
// openvpn-server@server. PKI material (certs/keys) is left in place,
// in place, exactly like RemoveOpenVPNInbound. Enabled inbounds are
// never touched, and with no registry rows at all the pass is a no-op:
// a registry that empty means "not installed", not "delete
// everything".
func (s *OpenVPNService) ReconcileOpenVPNDaemons() {
	if database.GetDB() == nil {
		return
	}
	inbounds := s.listOpenVPNInbounds()
	if len(inbounds) == 0 {
		return
	}
	entries, err := os.ReadDir(defaultServerDir)
	if err != nil {
		return // no server dir: OpenVPN is not installed on this box
	}
	var confRuntimeNames []string
	standalone := make(map[string]bool)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".conf")
		owned, err := isPanelOpenVPNConfig(filepath.Join(defaultServerDir, e.Name()))
		if err != nil || !owned {
			standalone[name] = true
			continue
		}
		confRuntimeNames = append(confRuntimeNames, name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Enabled/loaded openvpn-server@* units, best-effort: on a host
	// whose systemd/dbus is degraded the listing may fail, and the
	// pass degrades to the conf-based plan it has always run.
	// `systemctl list-unit-files` is NOT usable here: it only ever
	// lists the template (openvpn-server@.service, never instances),
	// so the old discovery always came back empty and an
	// enabled-but-configless unit (Turkey's openvpn-server@open,
	// restart counter 83+, no open.conf) was never stopped. Two
	// sources instead: loaded instances (list-units --all, any state)
	// plus the multi-user.target.wants symlinks (the enabled set,
	// including units not currently loaded).
	var enabledUnitNames []string
	var listUnitsOut string
	if out, err := s.execPrivileged(ctx, "systemctl", "list-units", "--all", "openvpn-server@*.service", "--no-legend"); err == nil {
		listUnitsOut = string(out)
	}
	var wantsDirNames []string
	if entries, err := os.ReadDir("/etc/systemd/system/multi-user.target.wants"); err == nil {
		for _, e := range entries {
			wantsDirNames = append(wantsDirNames, e.Name())
		}
	}
	enabledUnitNames = discoverOpenVPNServerUnits(listUnitsOut, wantsDirNames)
	enabledUnitNames = panelOpenVPNUnitsForReconcile(inbounds, enabledUnitNames, standalone)
	actions := planOpenVPNDaemonReconcile(inbounds, confRuntimeNames, enabledUnitNames, defaultServerDir)
	if len(actions) == 0 {
		// Still check the legacy instance below (it has no conf in
		// the server dir, so the plan above cannot see it).
		reconcileLegacyOpenVPNServerUnit(ctx, s)
		return
	}
	for _, a := range actions {
		_, _ = s.execPrivileged(ctx, "systemctl", "disable", "--now", a.Unit+".service")
		if a.Orphan && !a.UnitOnly {
			_ = os.Remove(a.ConfPath)
			_ = os.RemoveAll(a.CcdDir)
			logger.Warningf("openvpn reconcile: stopped and removed orphan daemon %s (no registry row)", a.RuntimeName)
		} else if a.UnitOnly {
			logger.Warningf("openvpn reconcile: stopped enabled-but-configless daemon unit %s", a.RuntimeName)
		} else {
			logger.Infof("openvpn reconcile: stopped disabled inbound daemon %s", a.RuntimeName)
		}
	}
	reconcileLegacyOpenVPNServerUnit(ctx, s)
}

// reconcileLegacyOpenVPNServerUnit stops the Debian-style openvpn@server
// instance when it is active. It reads /etc/openvpn/server.conf — the
// very file the panel's install script writes and copies there, served
// by the panel as openvpn-server@server — so when it runs it holds a
// duplicate tun/subnet next to the panel's daemon (Turkey: tun1
// 10.8.0.1/24 duplicating open-udp's tun0). The install script itself
// disables it; this pass re-asserts that whenever a host reboot (or a
// stray enable) brings it back. Best-effort: a host without the unit
// is a no-op.
//
// NOTE: openvpn@server is generator-created (/run/systemd/generator/
// openvpn.service.wants/ from /etc/openvpn/server.conf), so a plain
// `systemctl disable` does NOT stick across boot — the generator
// recreates the wants symlink from the conf file. The durable fix is
// the server.conf rename (server.conf.disabled on Turkey): with no
// conf file the generator creates nothing. This function only stops a
// live instance; it never deletes the conf.
func reconcileLegacyOpenVPNServerUnit(ctx context.Context, s *OpenVPNService) {
	legacy, err := isPanelOpenVPNConfig("/etc/openvpn/server.conf")
	if err != nil || !legacy {
		return
	}
	active, err := isPanelOpenVPNConfig(defaultServerConf)
	if err != nil || !active {
		return
	}
	if _, err := s.execPrivileged(ctx, "systemctl", "is-active", "--quiet", "openvpn-server@server.service"); err != nil {
		return
	}
	if _, err := s.execPrivileged(ctx, "systemctl", "is-active", "--quiet", "openvpn@server.service"); err != nil {
		return
	}
	if _, err := s.execPrivileged(ctx, "systemctl", "disable", "--now", "openvpn@server.service"); err != nil {
		logger.Warningf("openvpn reconcile: could not stop duplicate legacy openvpn@server: %v", err)
		return
	}
	logger.Warningf("openvpn reconcile: stopped duplicate legacy openvpn@server (same server.conf as openvpn-server@server)")
}

// GetLogForInbound returns recent log lines for one inbound's unit:
// the legacy-layout inbound keeps the legacy GetLog behaviour; others
// (including the module scope's default) read their per-inbound log
// file, falling back to the unit journal.
func (s *OpenVPNService) GetLogForInbound(ib *model.VpnInbound) (string, error) {
	if ib == nil || openVPNInboundUsesLegacyLayout(ib) {
		return s.GetLog()
	}
	rt := ovpnInboundRuntime(ib)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := s.execPrivilegedBash(ctx, fmt.Sprintf("cat %s 2>/dev/null | tail -n 200", rt.LogPath))
	if err == nil && len(strings.TrimSpace(string(out))) > 0 {
		return string(out), nil
	}
	out, err = s.execPrivilegedBash(ctx, fmt.Sprintf("journalctl -u %s -n 200 --no-pager 2>/dev/null", rt.Unit))
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// --- client entitlement ---------------------------------------------------

// UpdateClientEntitlement persists a client's inbound entitlement and/or
// static IP, validating the static IP against every entitled inbound's
// subnet, then queues the CCD convergence (see EnqueueOpenVPNClientSync)
// instead of running it inline.
func (s *OpenVPNService) UpdateClientEntitlement(name, storedIds, staticIp string, updateIds, updateIp bool) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}
	oldStored := user.InboundIds
	if updateIds {
		// Entitlements may only reference the user's OWN scope's
		// inbounds: ids from the other surface are dropped, so a stored
		// entitlement can never point across the split. A drop is a
		// REAL failure, not a silent no-op (F7): the add endpoint used
		// to report success:true while the row was created with
		// inbound_ids='' — a requested id of 9999, and even a valid
		// inbound-scope id (19) asked for a module-scope client,
		// vanished without a word. Name every dropped id and why, so
		// the caller can report the partial failure truthfully (the
		// same "OpenVPN inbound %d not found" wording the unified
		// flow's validator uses).
		own := s.listOpenVPNInboundsScoped(user.EffectiveScope())
		ownIds := make(map[int]bool, len(own))
		for i := range own {
			ownIds[own[i].Id] = true
		}
		allScopes := make(map[int]string)
		for _, ib := range s.listOpenVPNInbounds() {
			allScopes[ib.Id] = ib.EffectiveScope()
		}
		var kept []int
		var dropped []string
		for _, id := range model.ParseInboundIds(storedIds) {
			if ownIds[id] {
				kept = append(kept, id)
				continue
			}
			if scope, ok := allScopes[id]; ok {
				dropped = append(dropped, fmt.Sprintf("OpenVPN inbound %d not found in this client's scope (it belongs to the %s scope)", id, scope))
			} else {
				dropped = append(dropped, fmt.Sprintf("OpenVPN inbound %d not found", id))
			}
		}
		if len(dropped) > 0 {
			return fmt.Errorf("cannot attach inbound(s): %s", strings.Join(dropped, "; "))
		}
		user.InboundIds = model.FormatInboundIds(kept)
	}
	if updateIp {
		user.StaticIp = strings.TrimSpace(staticIp)
	}
	if user.StaticIp != "" {
		inbounds := s.listOpenVPNInboundsScoped(user.EffectiveScope())
		for _, id := range EntitledInboundIds(user.InboundIds, model.VpnInboundKindOpenVPN, inbounds) {
			for i := range inbounds {
				if inbounds[i].Id == id {
					if err := ValidateOpenVPNStaticIp(user.StaticIp, inbounds[i].Subnet); err != nil {
						return fmt.Errorf("static IP rejected for inbound %q: %w", inbounds[i].Name, err)
					}
				}
			}
		}
	}
	if err := db.Model(&user).Updates(map[string]any{
		"inbound_ids": user.InboundIds,
		"static_ip":   user.StaticIp,
	}).Error; err != nil {
		return err
	}
	if updateIds {
		// Keep the row-traffic baselines in step with the entitlement
		// change (gains baseline at current counters, losses drop).
		syncVpnUserBaselines(vpnBaselineUserOpenVPN, user.EffectiveScope(), user.Name,
			oldStored, user.InboundIds, user.Up, user.Down)
	}
	// The CCD refresh is NOT run inline: SyncAllCCD polls every
	// inbound's management socket, and on a host with a dead daemon
	// each poll burns its full dial+read deadline — an edit that had
	// already committed its entitlement hung for tens of seconds and
	// then reported failure. The durable client-sync queue converges
	// the CCD entries (and the client's block state) asynchronously.
	return EnqueueOpenVPNClientSync(user.Name)
}

// --- profiles ---------------------------------------------------------------

// openVPNInboundRemote resolves one inbound's client-facing endpoint:
// host = attached Host override → inbound RemoteHost → module
// remote-host setting → detected IP;
// port = attached Host port (when set) → inbound PublicRemotePort →
// module remote-port setting → 1194;
// proto = inbound Proto → module proto setting → tcp.
func openVPNInboundRemote(ib *model.VpnInbound) (host string, port int, proto string) {
	host = strings.TrimSpace(ib.RemoteHost)
	if host == "" {
		host = getOpenVPNSetting("openvpn_remote_host", "")
	}
	if host == "" {
		host = detectServerIP()
	}
	port = ib.PublicRemotePort()
	if port <= 0 {
		port, _ = strconv.Atoi(getOpenVPNSetting("openvpn_remote_port", "1194"))
	}
	if port <= 0 {
		port = 1194
	}
	proto = strings.ToLower(strings.TrimSpace(ib.Proto))
	if proto != "udp" && proto != "tcp" {
		proto = getOpenVPNSetting("openvpn_proto", "tcp")
	}
	if proto != "udp" && proto != "tcp" {
		proto = "tcp"
	}
	if addr, hostPort, _, ok := VpnInboundHostOverride(ib); ok {
		host = addr
		if hostPort > 0 {
			port = hostPort
		}
	}
	return host, port, proto
}

// readClientCertMaterial loads the CA, client cert (first PEM block) and
// client key used by every generated profile.
func readClientCertMaterial(name string) (ca, cert, key string, err error) {
	caPath := filepath.Join(defaultServerDir, "ca.crt")
	if _, statErr := os.Stat(caPath); os.IsNotExist(statErr) {
		caPath = filepath.Join(defaultEasyRsaDir, "pki", "ca.crt")
	}
	caData, err := os.ReadFile(caPath)
	if err != nil {
		return "", "", "", fmt.Errorf("failed to read ca.crt: %w", err)
	}
	crtRaw, err := os.ReadFile(filepath.Join(defaultEasyRsaDir, "pki", "issued", name+".crt"))
	if err != nil {
		return "", "", "", fmt.Errorf("failed to read %s.crt: %w", name, err)
	}
	keyData, err := os.ReadFile(filepath.Join(defaultEasyRsaDir, "pki", "private", name+".key"))
	if err != nil {
		return "", "", "", fmt.Errorf("failed to read %s.key: %w", name, err)
	}
	cleanCert := string(crtRaw)
	if matches := certPEMRegexp.FindAllString(cleanCert, -1); len(matches) > 0 {
		cleanCert = matches[0]
	}
	return strings.TrimSpace(string(caData)), strings.TrimSpace(cleanCert), strings.TrimSpace(string(keyData)), nil
}

// buildClientProfile renders the legacy client profile shape. When
// tlsCryptKey is non-empty an inline <tls-crypt> block is appended.
func buildClientProfile(proto, remoteIP string, remotePort int, authBlock, ca, cert, key, tlsCryptKey string) string {
	ovpn := fmt.Sprintf(`client
dev tun
proto %s
remote %s %d
resolv-retry infinite
nobind
persist-key
persist-tun
;remote-cert-tls server
data-ciphers AES-256-GCM:AES-128-GCM:CHACHA20-POLY1305
data-ciphers-fallback AES-256-GCM
cipher AES-256-GCM
auth SHA256
tun-mtu 1400
mssfix 1240
sndbuf 524288
rcvbuf 524288
tcp-nodelay
verb 3
%s
<ca>
%s
</ca>
<cert>
%s
</cert>
<key>
%s
</key>
`, proto, remoteIP, remotePort, authBlock, ca, cert, key)
	if strings.TrimSpace(tlsCryptKey) != "" {
		ovpn += fmt.Sprintf("<tls-crypt>\n%s\n</tls-crypt>\n", strings.TrimSpace(tlsCryptKey))
	}
	return ovpn
}

// GetClientConfigForInbound renders the .ovpn profile for one inbound,
// applying that inbound's auth mode and tls-crypt setting. (The legacy
// GetClientConfig remains the default-inbound, settings-driven path.)
func (s *OpenVPNService) GetClientConfigForInbound(user *model.OpenVPNUser, ib *model.VpnInbound) (string, error) {
	if user == nil {
		return "", errors.New("user is nil")
	}
	name := strings.TrimSpace(user.Name)
	if !validClientNameRegexp.MatchString(name) || name == "server" {
		return "", fmt.Errorf("invalid client name")
	}
	if ib == nil {
		// The profile belongs to the user's own scope: resolve THAT
		// scope's default, never the other surface's.
		ib = s.defaultOpenVPNInboundForScope(user.EffectiveScope())
	}
	if ib == nil {
		// No registry (fresh install): fall back to the legacy profile.
		return s.GetClientConfig(name, "", 0, true)
	}
	settings := ParseOvpnInboundSettings(ib)
	host, port, proto := openVPNInboundRemote(ib)

	ca, cert, key, err := readClientCertMaterial(name)
	if err != nil {
		return "", err
	}

	authBlock := ""
	if settings.AuthMode != "cert" && !user.CertOnly {
		authBlock = openVPNAuthPassBlock(user.Name, user.Password, true)
	}

	tlsCryptKey := ""
	if settings.TlsCrypt {
		data, err := os.ReadFile(filepath.Join(defaultServerDir, ovpnRuntimeName(ib)+"-tls.key"))
		if err != nil {
			return "", fmt.Errorf("failed to read tls-crypt key for inbound %q: %w", ib.Name, err)
		}
		tlsCryptKey = string(data)
	}

	return buildClientProfile(proto, host, port, authBlock, ca, cert, key, tlsCryptKey), nil
}

// MergeOpenVPNRemotes inserts extra "remote host port proto" lines into
// a base profile, immediately before its first <ca> block (or at the end
// when the profile has none). Entries may be full remote lines or bare
// "host port proto" triples. The base profile is otherwise untouched.
func MergeOpenVPNRemotes(baseProfile string, extraRemotes []string) string {
	var lines []string
	for _, r := range extraRemotes {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if !strings.HasPrefix(r, "remote ") {
			r = "remote " + r
		}
		lines = append(lines, r)
	}
	if len(lines) == 0 {
		return baseProfile
	}
	block := strings.Join(lines, "\n") + "\n"
	if idx := strings.Index(baseProfile, "<ca>"); idx >= 0 {
		return baseProfile[:idx] + block + baseProfile[idx:]
	}
	if !strings.HasSuffix(baseProfile, "\n") {
		baseProfile += "\n"
	}
	return baseProfile + block
}

// BuildAllInOneProfile builds one .ovpn whose remote lines cover every
// entitled, enabled inbound compatible with the first one (same authMode
// AND same tlsCrypt — mixing sign-in modes in one profile cannot work,
// Ovira §2.1). Incompatible/disabled entitled inbounds are reported in
// skipped with the reason.
func (s *OpenVPNService) BuildAllInOneProfile(user *model.OpenVPNUser) (profile string, skipped []string, err error) {
	if user == nil {
		return "", nil, errors.New("user is nil")
	}
	// Only the user's own scope's inbounds can appear in their merged
	// profile — the other surface's servers never leak into it.
	inbounds := s.listOpenVPNInboundsScoped(user.EffectiveScope())
	entitled := EntitledInboundIds(user.InboundIds, model.VpnInboundKindOpenVPN, inbounds)
	byId := map[int]*model.VpnInbound{}
	for i := range inbounds {
		byId[inbounds[i].Id] = &inbounds[i]
	}

	var first *model.VpnInbound
	var extraRemotes []string
	for _, id := range entitled {
		ib := byId[id]
		if ib == nil {
			continue
		}
		if !ib.Enable {
			skipped = append(skipped, fmt.Sprintf("%s: inbound disabled", ib.Name))
			continue
		}
		if first == nil {
			first = ib
			continue
		}
		fs, is := ParseOvpnInboundSettings(first), ParseOvpnInboundSettings(ib)
		if is.AuthMode != fs.AuthMode || is.TlsCrypt != fs.TlsCrypt {
			skipped = append(skipped, fmt.Sprintf("%s: incompatible authMode/tlsCrypt with %s", ib.Name, first.Name))
			continue
		}
		host, port, proto := openVPNInboundRemote(ib)
		extraRemotes = append(extraRemotes, fmt.Sprintf("%s %d %s", host, port, proto))
	}
	if first == nil {
		return "", skipped, errors.New("user is not entitled to any enabled OpenVPN inbound")
	}
	profile, err = s.GetClientConfigForInbound(user, first)
	if err != nil {
		return "", skipped, err
	}
	return MergeOpenVPNRemotes(profile, extraRemotes), skipped, nil
}

// ErrNoEntitledOpenVPNInbound reports that a user has no entitled,
// enabled OpenVPN inbound in their own scope, so no combined profile
// can be built for them. Subscription handlers map it to 404, exactly
// like the per-inbound and all-in-one downloads do when nothing is
// available.
var ErrNoEntitledOpenVPNInbound = errors.New("user is not entitled to any enabled OpenVPN inbound")

// BuildCombinedProfile builds the subscription's headline OpenVPN
// download (/{subid}/openvpn.ovpn): the user's entitled, enabled
// OpenVPN inbounds of their OWN scope, each rendered in full by
// GetClientConfigForInbound (so remote host/port/proto, tls-crypt and
// auth mode match the per-inbound downloads byte for byte) and
// concatenated into one file. This is the same set /info exposes as
// openvpn.profiles for an inbound-scope user.
//
// The legacy GetClientConfig it replaces was scope-blind in effect:
// it always rendered the module settings' endpoint (server IP, port
// 1194, proto tcp), so an identity entitled only to a named inbound
// received a profile for a server they were never entitled to.
//
// When the user's scope has no registry rows at all (a pre-registry
// install), the historic settings-driven profile is served unchanged.
func (s *OpenVPNService) BuildCombinedProfile(user *model.OpenVPNUser) (string, error) {
	if user == nil {
		return "", errors.New("user is nil")
	}
	inbounds := s.listOpenVPNInboundsScoped(user.EffectiveScope())
	if len(inbounds) == 0 {
		return s.GetClientConfig(user.Name, "", 0, false)
	}
	entitled := EntitledInboundIds(user.InboundIds, model.VpnInboundKindOpenVPN, inbounds)
	entitledSet := make(map[int]bool, len(entitled))
	for _, id := range entitled {
		entitledSet[id] = true
	}
	var profiles []string
	for i := range inbounds {
		ib := &inbounds[i]
		if !entitledSet[ib.Id] || !ib.Enable {
			continue
		}
		profile, err := s.GetClientConfigForInbound(user, ib)
		if err != nil {
			return "", err
		}
		profiles = append(profiles, strings.TrimSpace(profile))
	}
	if len(profiles) == 0 {
		return "", ErrNoEntitledOpenVPNInbound
	}
	return strings.Join(profiles, "\n\n") + "\n", nil
}

// --- certificate replacement ------------------------------------------------

// issueClientCert issues a fresh client certificate for name via
// easy-rsa, falling back to direct openssl signing with the server CA
// (the approach AddClient has always used). Callers hold s.lock.
func (s *OpenVPNService) issueClientCert(name string) error {
	crtFile := filepath.Join(defaultEasyRsaDir, "pki", "issued", name+".crt")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cmd := fmt.Sprintf("cd %s && ./easyrsa --batch build-client-full %s nopass", defaultEasyRsaDir, name)
	out, err := s.execPrivilegedBash(ctx, cmd)
	if err == nil {
		if _, statErr := os.Stat(crtFile); statErr == nil {
			return nil
		}
	}
	// The openssl fallback signs with the SHARED PKI's CA — the CA
	// every issued certificate chains to. The server directory's copies
	// are only a fallback for deployments whose PKI was never synced;
	// signing with a server-dir CA the PKI does not hold would produce
	// certificates no daemon (verifying against the PKI CA) accepts.
	opensslCmd := fmt.Sprintf(`
mkdir -p %[1]s/pki/reqs %[1]s/pki/issued %[1]s/pki/private %[1]s/pki/inline
[ -f %[1]s/vars ] || touch %[1]s/vars
CA_CRT=%[1]s/pki/ca.crt
CA_KEY=%[1]s/pki/private/ca.key
[ -f "$CA_CRT" ] || CA_CRT=%[2]s/ca.crt
[ -f "$CA_KEY" ] || CA_KEY=%[2]s/ca.key
openssl req -new -nodes -newkey rsa:2048 \
    -keyout %[1]s/pki/private/%[3]s.key \
    -out /tmp/%[3]s.csr -subj "/CN=%[3]s" >/dev/null 2>&1
cat << 'EOF_EXT' > /tmp/%[3]s.ext
basicConstraints = CA:FALSE
keyUsage = digitalSignature
extendedKeyUsage = clientAuth
EOF_EXT
openssl x509 -req -in /tmp/%[3]s.csr \
    -CA "$CA_CRT" -CAkey "$CA_KEY" \
    -CAcreateserial -out %[1]s/pki/issued/%[3]s.crt -days 3650 -extfile /tmp/%[3]s.ext >/dev/null 2>&1
rm -f /tmp/%[3]s.csr /tmp/%[3]s.ext
`, defaultEasyRsaDir, defaultServerDir, name)
	if outOss, errOss := s.execPrivilegedBash(ctx, opensslCmd); errOss != nil {
		return fmt.Errorf("failed to create client: %v (output: %s / openssl: %s)", err, string(out), string(outOss))
	}
	if _, statErr := os.Stat(crtFile); statErr != nil {
		return fmt.Errorf("certificate was not generated: %v", statErr)
	}
	return nil
}

// --- certificate revocation (CRL) ------------------------------------------
//
// All inbounds share one CA (defaultEasyRsaDir's PKI), so a single
// published CRL serves every daemon. Revoking a certificate in the
// easy-rsa index changes nothing by itself: the daemons only enforce
// revocation when their config carries crl-verify AND the CRL file it
// points at is regenerated after the revoke. The helpers below own that
// lifecycle: regenerate after every revoke, and converge existing
// deployments (publish the CRL, patch the legacy default config) from
// the inbound sync path.

// openVPNCrlPath is where the CA's current CRL is published for the
// daemons. It lives next to the CA certificate every server config
// already references. A var (with the production default) so tests can
// publish into a synthetic stack tree.
var openVPNCrlPath = "/etc/openvpn/server/crl.pem"

// openVPNEasyRSACADBScaffold returns shell lines that create the
// easy-rsa CA-database files a PKI built OUTSIDE easy-rsa is missing.
// The panel's own installer (and any hand-assembled PKI) creates the
// CA with raw openssl: that yields ca.crt/ca.key, index.txt and
// crlnumber, but NOT index.txt.attr, serial or the certs_by_serial
// directory — and easy-rsa's verify_ca_init (run by gen-crl, revoke
// and build-*-full) refuses to operate without all of them, so CRL
// regeneration failed on exactly the deployments that predate CRL
// support. The lines are pure scaffolding: existing files are never
// touched, and the initial serial continues from openssl's ca.srl
// counter when one exists so the two issuance paths cannot hand out
// the same serial twice.
func openVPNEasyRSACADBScaffold() string {
	return fmt.Sprintf(`[ -f %[1]s/pki/index.txt ] || touch %[1]s/pki/index.txt
[ -f %[1]s/pki/index.txt.attr ] || printf 'unique_subject = no\n' > %[1]s/pki/index.txt.attr
[ -f %[1]s/pki/serial ] || cp -f %[1]s/pki/ca.srl %[1]s/pki/serial 2>/dev/null || printf '01\n' > %[1]s/pki/serial
[ -f %[1]s/pki/crlnumber ] || printf '01\n' > %[1]s/pki/crlnumber
mkdir -p %[1]s/pki/certs_by_serial`, defaultEasyRsaDir)
}

// openVPNGenCRLScript builds the shell script that (re)generates the
// CRL from the easy-rsa index and publishes it at openVPNCrlPath. The
// scaffolding lines make it work on deployments whose PKI predates CRL
// support (no index.txt / crlnumber yet, CA material only in the server
// directory): gen-crl then produces a valid, initially empty CRL. A
// missing crl.pem is the NORMAL starting state, never an input: the
// script creates it via gen-crl and only then copies it out.
func openVPNGenCRLScript() string {
	return fmt.Sprintf(`mkdir -p %[1]s/pki/issued %[1]s/pki/private %[1]s/pki/reqs
[ -f %[1]s/vars ] || touch %[1]s/vars
[ -f %[1]s/pki/ca.crt ] || cp -f /etc/openvpn/server/ca.crt %[1]s/pki/ca.crt
[ -f %[1]s/pki/private/ca.key ] || cp -f /etc/openvpn/server/ca.key %[1]s/pki/private/ca.key
%[3]s
cd %[1]s && ./easyrsa --batch gen-crl
cp -f %[1]s/pki/crl.pem %[2]s
chmod 644 %[2]s
`, defaultEasyRsaDir, openVPNCrlPath, openVPNEasyRSACADBScaffold())
}

// regenerateOpenVPNCRL regenerates and publishes the CRL now. A failure
// is returned (never hidden): without a fresh CRL a revoked certificate
// keeps authenticating.
func (s *OpenVPNService) regenerateOpenVPNCRL(ctx context.Context) error {
	out, err := s.execPrivilegedBash(ctx, openVPNGenCRLScript())
	if err != nil {
		return fmt.Errorf("gen-crl failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if _, err := os.Stat(openVPNCrlPath); err != nil {
		return fmt.Errorf("CRL was not published to %s: %w", openVPNCrlPath, err)
	}
	return nil
}

// ensureOpenVPNCRL publishes the CRL if it is missing (generating a
// valid empty one when nothing was revoked yet). Daemon configs
// reference the file via crl-verify and OpenVPN refuses to start when
// it is absent, so every path that (re)writes a cert-verifying config
// ensures it first; it also converges deployments where certificates
// were revoked before CRL support existed.
func (s *OpenVPNService) ensureOpenVPNCRL(ctx context.Context) error {
	if _, err := os.Stat(openVPNCrlPath); err == nil {
		return nil
	}
	return s.regenerateOpenVPNCRL(ctx)
}

// ensureOpenVPNCRLDirective idempotently adds the crl-verify directive
// to an existing server config file (the legacy default config is only
// written at install time, so upgrades converge through here). A
// missing file is not an error: there is no daemon to converge.
func ensureOpenVPNCRLDirective(confPath string) error {
	data, err := os.ReadFile(confPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "crl-verify") {
			return nil
		}
	}
	content := strings.TrimRight(string(data), "\n") + "\ncrl-verify " + openVPNCrlPath + "\n"
	return writeModuleConfigFile(confPath, []byte(content), 0644)
}

// restoreIssuedCertForRevoke puts a client's issued certificate file
// back from the CA database's certs_by_serial copy when the file
// itself is gone. DeleteClient removes the cert material in-process
// the moment the row is deleted (its anti-resurrection guarantee), so
// a revoke that runs later — the queued client-sync task — finds no
// issued file, and easy-rsa refuses to revoke a certificate it cannot
// find on disk: the index entry would stay valid and the regenerated
// CRL would not list the certificate. The CA database keeps its own
// copy of every easy-rsa-issued cert under certs_by_serial/<serial>,
// keyed by the serial in the cert's index entry; restoring from it
// lets the revoke proceed. Best-effort: a cert the openssl fallback
// issued is in neither the index nor certs_by_serial, and its revoke
// behaves exactly as it did before (the files are gone; the CRL
// regeneration still runs).
func restoreIssuedCertForRevoke(name string) {
	issuedPath := filepath.Join(defaultEasyRsaDir, "pki", "issued", name+".crt")
	if _, err := os.Stat(issuedPath); err == nil {
		return
	}
	indexData, err := os.ReadFile(filepath.Join(defaultEasyRsaDir, "pki", "index.txt"))
	if err != nil {
		return
	}
	serial := ""
	for _, line := range strings.Split(string(indexData), "\n") {
		fields := strings.Fields(line)
		// Valid (V) index entries read: V <expiry> <serial> unknown /CN=<name>
		if len(fields) >= 5 && fields[0] == "V" && fields[len(fields)-1] == "/CN="+name {
			serial = fields[2] // keep scanning: the LAST valid entry is the current cert
		}
	}
	if serial == "" {
		return
	}
	data, err := os.ReadFile(filepath.Join(defaultEasyRsaDir, "pki", "certs_by_serial", serial+".pem"))
	if err != nil {
		return
	}
	_ = os.WriteFile(issuedPath, data, 0644)
}

// revokeClientCert revokes and removes a client's certificate material
// WITHOUT touching its database row (DeleteClient's revoke mechanics).
// Afterwards the CRL is regenerated and published, which is what makes
// the revocation real: every cert-verifying daemon checks the
// presented certificate against it (OpenVPN re-reads the CRL file when
// its mtime changes, so no daemon restart is needed).
func (s *OpenVPNService) revokeClientCert(name string) {
	// The cert files may already be gone (DeleteClient removed them
	// inline before queueing this revoke): restore the issued cert
	// from the CA database so easy-rsa can revoke it at all.
	restoreIssuedCertForRevoke(name)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// The CA-database scaffolding comes first: without index.txt.attr /
	// serial / certs_by_serial, easy-rsa's revoke dies in verify_ca_init
	// on a PKI built by the openssl installer path, the index never
	// records the revocation, and the regenerated CRL would not list
	// the certificate at all.
	cmd := openVPNEasyRSACADBScaffold() + "\n" + fmt.Sprintf("mkdir -p %s/pki/reqs %s/pki/inline && [ -f %s/vars ] || touch %s/vars && cd %s && (./easyrsa --batch revoke %s >/dev/null 2>&1 || true) && rm -f pki/issued/%s.crt pki/private/%s.key pki/reqs/%s.req pki/inline/%s.inline",
		defaultEasyRsaDir, defaultEasyRsaDir, defaultEasyRsaDir, defaultEasyRsaDir, defaultEasyRsaDir, name, name, name, name, name)
	_, _ = s.execPrivilegedBash(ctx, cmd)
	if err := s.regenerateOpenVPNCRL(ctx); err != nil {
		// The DB row is already gone / the replacement cert is about
		// to be issued; failing the caller would not restore the old
		// cert. But a stale CRL means the revoked certificate keeps
		// working, so the failure must be loud, never hidden.
		logger.Errorf("openvpn: regenerate CRL after revoking %s: %v", name, err)
	}
	// The script removes the cert material itself, but only when the
	// privileged path actually ran: on a host whose systemd/dbus is
	// dead it may never execute, and any file it leaves behind —
	// including the copy restoreIssuedCertForRevoke just put back —
	// would be re-adopted as a fresh user row by the next GetStatus.
	// Removing the material in-process closes that hole for every
	// caller (DeleteClient's guarantee, ReplaceOpenVPNCertificate's
	// clean slate for the fresh issue that follows).
	removeOpenVPNClientCertFiles(name)
}

// ReplaceOpenVPNCertificate invalidates a client's existing certificate
// and issues a fresh one (Ovira's explicit "Replace certificate" action):
// the client is kicked from every inbound, the old cert is revoked via
// DeleteClient's mechanics but the DB row (limits, traffic, sub id) is
// kept, a new cert is issued, and the fresh default-inbound profile is
// returned. Old profiles stop working because their key material is gone.
func (s *OpenVPNService) ReplaceOpenVPNCertificate(name string) (string, error) {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	if !validClientNameRegexp.MatchString(name) || name == "server" {
		return "", fmt.Errorf("invalid client name")
	}
	db := database.GetDB()
	if db == nil {
		return "", errors.New("db not initialized")
	}
	var user model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return "", fmt.Errorf("client '%s' not found", name)
	}

	_ = s.KillClient(name)
	s.revokeClientCert(name)

	if err := s.requireOpenVPNStackLocked(); err != nil {
		return "", err
	}
	if err := s.issueClientCert(name); err != nil {
		return "", err
	}
	if err := s.SyncAllCCD(); err != nil {
		// The config itself is valid; the CCD refresh is a side sync
		// whose failure is logged (and retried by the periodic job)
		// rather than failing the download.
		logger.Errorf("openvpn: CCD sync before config download: %v", err)
	}
	return s.GetClientConfigForInbound(&user, s.defaultOpenVPNInbound())
}
