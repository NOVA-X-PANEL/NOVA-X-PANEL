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

// ovpnInboundRuntime maps an inbound to its daemon runtime layout. The
// default inbound maps onto the exact legacy layout; any other inbound
// named X gets its own conf, CCD dir, management port (7600+id) and
// template-unit instance.
func ovpnInboundRuntime(ib *model.VpnInbound) ovpnRuntime {
	if ib == nil || ib.IsDefault {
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
	mgmtPort := 7600 + ib.Id
	return ovpnRuntime{
		ConfPath:   filepath.Join(defaultServerDir, ib.Name+".conf"),
		CcdDir:     "/etc/openvpn/ccd-" + ib.Name,
		MgmtAddr:   fmt.Sprintf("127.0.0.1:%d", mgmtPort),
		MgmtPort:   mgmtPort,
		Unit:       "openvpn-server@" + ib.Name,
		StatusPath: "/var/log/openvpn/openvpn-status-" + ib.Name + ".log",
		LogPath:    "/var/log/openvpn/openvpn-" + ib.Name + ".log",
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
	"crl-verify": true, "user": true, "group": true, "dev": true,
	"port": true, "proto": true, "server": true, "server-ipv6": true,
	"verify-client-cert": true, "username-as-common-name": true,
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
//   - userpass: certpass directives + verify-client-cert none +
//     username-as-common-name (the legacy behaviour).
func RenderOpenVPNServerConfig(ib *model.VpnInbound, settings OvpnInboundSettings) string {
	rt := ovpnInboundRuntime(ib)
	name := ib.Name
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
	b.WriteString("verb 3\n")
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
	case "certpass":
		b.WriteString("script-security 2\n")
		b.WriteString("auth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file\n")
		b.WriteString("client-connect /usr/local/x-ui/bin/openvpn-auth.py\n")
		b.WriteString("client-disconnect /usr/local/x-ui/bin/openvpn-auth.py\n")
	default: // userpass
		b.WriteString("script-security 2\n")
		b.WriteString("auth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file\n")
		b.WriteString("client-connect /usr/local/x-ui/bin/openvpn-auth.py\n")
		b.WriteString("client-disconnect /usr/local/x-ui/bin/openvpn-auth.py\n")
		b.WriteString("verify-client-cert none\n")
		b.WriteString("username-as-common-name\n")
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
	if database.GetDB() == nil {
		return nil
	}
	inbounds, err := NewVpnInboundService().ListInbounds(model.VpnInboundKindOpenVPN)
	if err != nil {
		return nil
	}
	return inbounds
}

func (s *OpenVPNService) defaultOpenVPNInbound() *model.VpnInbound {
	if database.GetDB() == nil {
		return nil
	}
	ib, err := NewVpnInboundService().DefaultInbound(model.VpnInboundKindOpenVPN)
	if err != nil {
		return nil
	}
	return ib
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

// aggregateSessions polls every inbound's management socket once and
// returns the combined session list (per-inbound failures are skipped:
// a stopped inbound simply has no sessions).
func (s *OpenVPNService) aggregateSessions() []OpenVPNLiveSession {
	var all []OpenVPNLiveSession
	for _, addr := range s.allMgmtAddrs() {
		sessions, err := s.QueryManagementSessionsFor(addr)
		if err != nil {
			continue
		}
		all = append(all, sessions...)
	}
	return all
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
	inbounds := s.listOpenVPNInbounds()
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
// entry removed.
func (s *OpenVPNService) syncCCDForUser(u *model.OpenVPNUser, inbounds []model.VpnInbound, blocked bool) {
	for i := range inbounds {
		ib := &inbounds[i]
		rt := ovpnInboundRuntime(ib)
		if UserEntitledTo(u.InboundIds, ib, inbounds) {
			_ = writeCCDEntry(rt, ib.Subnet, u.Name, blocked, u.StaticIp)
		} else {
			_ = os.Remove(filepath.Join(rt.CcdDir, u.Name))
		}
	}
}

// --- inbound lifecycle ----------------------------------------------------

// SyncOpenVPNInbound materialises one inbound's daemon instance. The
// default inbound keeps the legacy path: EnsureNAT-style patching of the
// live server.conf plus a CCD sync — the default server.conf is NEVER
// wholesale-rewritten. A non-default inbound gets its own server cert
// from the existing CA, rendered config, CCD dir, NAT rule and unit.
func (s *OpenVPNService) SyncOpenVPNInbound(ib *model.VpnInbound) error {
	if ib == nil {
		return errors.New("inbound is nil")
	}
	if ib.IsDefault {
		s.EnsureNAT()
		return s.SyncAllCCD()
	}
	settings := ParseOvpnInboundSettings(ib)
	rt := ovpnInboundRuntime(ib)

	s.deployAuthHooks()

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
	crtPath := filepath.Join(defaultServerDir, ib.Name+".crt")
	keyPath := filepath.Join(defaultServerDir, ib.Name+".key")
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
`, ib.Name, keyPath, crtPath)
		if out, err := s.execPrivilegedBash(ctx, script); err != nil {
			return fmt.Errorf("failed to issue server certificate for inbound %q: %v (%s)", ib.Name, err, strings.TrimSpace(string(out)))
		}
		if _, err := os.Stat(crtPath); err != nil {
			return fmt.Errorf("server certificate for inbound %q was not generated", ib.Name)
		}
	}

	if settings.TlsCrypt {
		tlsKeyPath := filepath.Join(defaultServerDir, ib.Name+"-tls.key")
		if _, err := os.Stat(tlsKeyPath); err != nil {
			if out, err := s.execPrivileged(ctx, "openvpn", "--genkey", "secret", tlsKeyPath); err != nil {
				return fmt.Errorf("failed to generate tls-crypt key for inbound %q: %v (%s)", ib.Name, err, strings.TrimSpace(string(out)))
			}
		}
	}

	if err := os.WriteFile(rt.ConfPath, []byte(RenderOpenVPNServerConfig(ib, settings)), 0644); err != nil {
		return err
	}

	if ib.Subnet != "" {
		ensureModuleNAT(ib.Subnet)
	}

	if _, err := s.execPrivileged(ctx, "systemctl", "enable", "--now", rt.Unit+".service"); err != nil {
		// The unit may still have started; surface the failure.
		return fmt.Errorf("failed to enable/start %s: %w", rt.Unit, err)
	}
	return s.SyncAllCCD()
}

// RemoveOpenVPNInbound tears down one non-default inbound's daemon
// instance: stop+disable the unit, delete its config and CCD dir. PKI
// material (server cert/key, tls-crypt key) is deliberately left in
// place so a re-created inbound of the same name reuses it.
func (s *OpenVPNService) RemoveOpenVPNInbound(ib *model.VpnInbound) error {
	if ib == nil {
		return errors.New("inbound is nil")
	}
	if ib.IsDefault {
		return errors.New("the default OpenVPN inbound cannot be removed")
	}
	rt := ovpnInboundRuntime(ib)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = s.execPrivileged(ctx, "systemctl", "disable", "--now", rt.Unit+".service")
	_ = os.Remove(rt.ConfPath)
	_ = os.RemoveAll(rt.CcdDir)
	return nil
}

// GetLogForInbound returns recent log lines for one inbound's unit:
// the default inbound keeps the legacy GetLog behaviour; others read
// their per-inbound log file, falling back to the unit journal.
func (s *OpenVPNService) GetLogForInbound(ib *model.VpnInbound) (string, error) {
	if ib == nil || ib.IsDefault {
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
// subnet, then refreshes all CCD entries.
func (s *OpenVPNService) UpdateClientEntitlement(name, storedIds, staticIp string, updateIds, updateIp bool) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}
	if updateIds {
		user.InboundIds = storedIds
	}
	if updateIp {
		user.StaticIp = strings.TrimSpace(staticIp)
	}
	if user.StaticIp != "" {
		inbounds := s.listOpenVPNInbounds()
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
	return s.SyncAllCCD()
}

// --- profiles ---------------------------------------------------------------

// openVPNInboundRemote resolves one inbound's client-facing endpoint:
// host = inbound RemoteHost → module remote-host setting → detected IP;
// port = inbound PublicRemotePort → module remote-port setting → 1194;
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
		ib = s.defaultOpenVPNInbound()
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
	if settings.AuthMode != "cert" {
		authBlock = openVPNAuthPassBlock(user.Name, user.Password, true)
	}

	tlsCryptKey := ""
	if settings.TlsCrypt {
		data, err := os.ReadFile(filepath.Join(defaultServerDir, ib.Name+"-tls.key"))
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
	inbounds := s.listOpenVPNInbounds()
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
	opensslCmd := fmt.Sprintf(`
mkdir -p /etc/openvpn/easy-rsa/pki/reqs /etc/openvpn/easy-rsa/pki/issued /etc/openvpn/easy-rsa/pki/private /etc/openvpn/easy-rsa/pki/inline
[ -f /etc/openvpn/easy-rsa/vars ] || touch /etc/openvpn/easy-rsa/vars
openssl req -new -nodes -newkey rsa:2048 \
    -keyout /etc/openvpn/easy-rsa/pki/private/%s.key \
    -out /tmp/%s.csr -subj "/CN=%s" >/dev/null 2>&1
cat << 'EOF_EXT' > /tmp/%s.ext
basicConstraints = CA:FALSE
keyUsage = digitalSignature
extendedKeyUsage = clientAuth
EOF_EXT
openssl x509 -req -in /tmp/%s.csr \
    -CA /etc/openvpn/server/ca.crt -CAkey /etc/openvpn/server/ca.key \
    -CAcreateserial -out /etc/openvpn/easy-rsa/pki/issued/%s.crt -days 3650 -extfile /tmp/%s.ext >/dev/null 2>&1
rm -f /tmp/%s.csr /tmp/%s.ext
`, name, name, name, name, name, name, name, name, name)
	if outOss, errOss := s.execPrivilegedBash(ctx, opensslCmd); errOss != nil {
		return fmt.Errorf("failed to create client: %v (output: %s / openssl: %s)", err, string(out), string(outOss))
	}
	if _, statErr := os.Stat(crtFile); statErr != nil {
		return fmt.Errorf("certificate was not generated: %v", statErr)
	}
	return nil
}

// revokeClientCert revokes and removes a client's certificate material
// WITHOUT touching its database row (DeleteClient's revoke mechanics).
func (s *OpenVPNService) revokeClientCert(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := fmt.Sprintf("mkdir -p %s/pki/reqs %s/pki/inline && [ -f %s/vars ] || touch %s/vars && cd %s && (./easyrsa --batch revoke %s >/dev/null 2>&1 || true) && rm -f pki/issued/%s.crt pki/private/%s.key pki/reqs/%s.req pki/inline/%s.inline",
		defaultEasyRsaDir, defaultEasyRsaDir, defaultEasyRsaDir, defaultEasyRsaDir, defaultEasyRsaDir, name, name, name, name, name)
	_, _ = s.execPrivilegedBash(ctx, cmd)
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

	if err := s.ensureEasyRSALocked(); err != nil {
		return "", fmt.Errorf("failed to initialize openvpn easy-rsa environment: %w", err)
	}
	if err := s.issueClientCert(name); err != nil {
		return "", err
	}
	_ = s.SyncAllCCD()
	return s.GetClientConfigForInbound(&user, s.defaultOpenVPNInbound())
}
