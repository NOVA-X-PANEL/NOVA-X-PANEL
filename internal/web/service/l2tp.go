package service

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
)

// L2TP/IPsec module — a sibling of the OpenVPN module built on the stock
// strongSwan + xl2tpd + pppd stack, following the same shape (panel-owned
// daemon config, DB users keyed by SubId, a polling accounting/enforcement
// job, generated subscription artifacts).
//
// L2TP differs from OpenVPN/ocserv in ways that shape this implementation
// (see PROTOCOL_STUDY_L2TP_CISCO.md):
//
//   - THREE daemons, no single management interface. Identity exists only at
//     the PPP layer; the IPsec layer uses ONE per-module PSK (Ovira scopes
//     the PSK per-inbound; Nova has one L2TP "inbound", so per-module).
//   - Credentials are files: /etc/ppp/chap-secrets (PPP auth, read by pppd
//     at every login — rewrites apply to the NEXT connection, no reload) and
//     /etc/ipsec.secrets (PSK + per-user EAP secrets for IKEv2). Both are
//     rendered from the DB by SyncSecrets; only eligible users (enabled, not
//     expired, not over quota, not combined-blocked) are rendered.
//   - Accounting is APPROXIMATE BY CONSTRUCTION: there is no per-user byte
//     counter anywhere in the stack. The panel combines (a) pppd ip-up hook
//     records that bind an interface (pppN) to the authenticated username,
//     (b) live /sys/class/net/<pppN> counters folded in as deltas, and
//     (c) ip-down hook records with the session's final interface counters.
//     Prefer pppd's own final byte counters, which are available even
//     after the interface disappears. Fall back to the interface and then
//     to the last sample if neither source is available. IKEv2 sessions do not
//     pass through PPP at all; they are metered separately by polling
//     `ipsec statusall` (see syncIKEv2Sessions in l2tp_ipsec.go) — the same
//     approximation class: sessions that start and end between polls are
//     missed entirely, and a closed SA's final bytes are lost.
//   - chap-secrets needs the clear-text password (MS-CHAPv2), so — exactly
//     like OpenVPNUser.Password — the DB keeps it and the file is 0600.

const (
	l2tpIPSecConfPath    = "/etc/ipsec.conf"
	l2tpIPSecSecretsPath = "/etc/ipsec.secrets"
	l2tpXl2tpdConfPath   = "/etc/xl2tpd/xl2tpd.conf"
	l2tpPPPOptionsPath   = "/etc/ppp/options.xl2tpd"
	l2tpChapSecretsPath  = "/etc/ppp/chap-secrets"
	l2tpIPUpHookPath     = "/etc/ppp/ip-up.d/99-nova-l2tp"
	l2tpIPDownHookPath   = "/etc/ppp/ip-down.d/99-nova-l2tp"
	l2tpSpoolBase        = "/var/lib/x-ui/l2tp"
	l2tpServerCertPath   = "/etc/ipsec.d/certs/nova-server.pem"
	l2tpServerKeyPath    = "/etc/ipsec.d/private/nova-server-key.pem"

	defaultL2TPSubnet = "10.10.0.0/24"
	defaultL2TPDNS    = "1.1.1.1"
	defaultL2TPDNS2   = "8.8.8.8"
)

// Path overrides used by tests (same pattern as the OpenVPN module).
var (
	l2tpChapSecretsOverride    string
	l2tpIPSecSecretsOverride   string
	l2tpSpoolBaseOverride      string
	l2tpIPUpHookPathOverride   string
	l2tpIPDownHookPathOverride string
	l2tpSysNetDir              = "/sys/class/net"
)

func getL2TPIPUpHookPath() string {
	if l2tpIPUpHookPathOverride != "" {
		return l2tpIPUpHookPathOverride
	}
	return l2tpIPUpHookPath
}

func getL2TPIPDownHookPath() string {
	if l2tpIPDownHookPathOverride != "" {
		return l2tpIPDownHookPathOverride
	}
	return l2tpIPDownHookPath
}

func getL2TPChapSecretsPath() string {
	if l2tpChapSecretsOverride != "" {
		return l2tpChapSecretsOverride
	}
	return l2tpChapSecretsPath
}

func getL2TPIPSecSecretsPath() string {
	if l2tpIPSecSecretsOverride != "" {
		return l2tpIPSecSecretsOverride
	}
	return l2tpIPSecSecretsPath
}

func getL2TPSpoolBase() string {
	if l2tpSpoolBaseOverride != "" {
		return l2tpSpoolBaseOverride
	}
	return l2tpSpoolBase
}

func l2tpSessionsDir() string { return filepath.Join(getL2TPSpoolBase(), "sessions") }
func l2tpFinalDir() string    { return filepath.Join(getL2TPSpoolBase(), "final") }

var l2tpTrafficMu sync.Mutex

// L2TPSettings is the module's persisted configuration.
type L2TPSettings struct {
	RemoteHost string `json:"remote_host"`
	PSK        string `json:"psk"`
	Subnet     string `json:"subnet"`
	DNS1       string `json:"dns1"`
	DNS2       string `json:"dns2"`
}

func loadL2TPSettings() L2TPSettings {
	st := L2TPSettings{
		RemoteHost: moduleSettingGet("l2tp_remote_host", ""),
		PSK:        moduleSettingGet("l2tp_psk", ""),
		Subnet:     moduleSettingGet("l2tp_subnet", defaultL2TPSubnet),
		DNS1:       moduleSettingGet("l2tp_dns1", defaultL2TPDNS),
		DNS2:       moduleSettingGet("l2tp_dns2", defaultL2TPDNS2),
	}
	if st.Subnet == "" {
		st.Subnet = defaultL2TPSubnet
	}
	return st
}

// effectiveL2TPSubnet is the single source of truth (D4): inbound row subnet wins, module setting is fallback.
func effectiveL2TPSubnet(l2tpInbound *model.VpnInbound, moduleSubnet string) string {
	if l2tpInbound != nil && strings.TrimSpace(l2tpInbound.Subnet) != "" {
		return strings.TrimSpace(l2tpInbound.Subnet)
	}
	if strings.TrimSpace(moduleSubnet) != "" {
		return strings.TrimSpace(moduleSubnet)
	}
	return defaultL2TPSubnet
}

// EffectiveVpnInboundSubnet is the subnet the inbound lists should
// display for one registry row: the row's own Subnet when set,
// otherwise the effective pool — the l2tp_subnet module setting for
// L2TP, the resolved IKEv2 pool for IKEv2. The registry Subnet is
// usually empty for IPsec rows (the pool lives in the module setting),
// so the raw value rendered as "-" on the module page while the
// status API reported the real pool (F4). OpenVPN/OpenConnect rows
// show their stored Subnet unchanged.
func EffectiveVpnInboundSubnet(ib *model.VpnInbound) string {
	if ib == nil {
		return ""
	}
	switch ib.Kind {
	case model.VpnInboundKindL2TP:
		return effectiveL2TPSubnet(ib, loadL2TPSettings().Subnet)
	case model.VpnInboundKindIKEv2:
		_, l2tpIb := loadIPSecInbounds()
		return resolveIKEv2Pool(ib, effectiveL2TPSubnet(l2tpIb, loadL2TPSettings().Subnet))
	default:
		return ib.Subnet
	}
}
func l2tpInboundForStatus() *model.VpnInbound { _, ib := loadIPSecInbounds(); return ib }
func (s *L2TPService) effectiveSubnet() string {
	_, l2tpIb := loadIPSecInbounds()
	return effectiveL2TPSubnet(l2tpIb, loadL2TPSettings().Subnet)
}

func (st L2TPSettings) remoteHost() string {
	if h := strings.TrimSpace(st.RemoteHost); h != "" {
		return h
	}
	return detectServerIP()
}

// L2TPSubEndpoint returns the public server + PSK the subscription page
// shows for the L2TP / IKEv2 blocks. The PSK is the effective one: the
// l2tp inbound's own PSK, falling back to the module setting. A Host
// attached to the L2TP inbound overrides the server address.
func L2TPSubEndpoint() (host string, psk string) {
	st := loadL2TPSettings()
	_, l2tpInbound := loadIPSecInbounds()
	// Shared chain (fixed12): module remote host -> the L2TP inbound's
	// own remoteHost -> attached Host override. The inbound step was
	// missing, so the subscription /info blocks advertised the raw
	// server IP whenever the module setting was unset.
	host = st.remoteHost()
	if l2tpInbound != nil && strings.TrimSpace(l2tpInbound.RemoteHost) != "" {
		host = strings.TrimSpace(l2tpInbound.RemoteHost)
	}
	if addr, _, _, ok := VpnInboundHostOverride(l2tpInbound); ok {
		host = addr
	}
	return host, effectiveL2TPPSK(l2tpInbound)
}

// l2tpCred is one credential pair for the file renderers.
type l2tpCred struct {
	Name     string
	Password string
}

// validL2TPSecret reports whether a password/PSK can be embedded safely in
// chap-secrets / ipsec.secrets (no whitespace, quotes or backslashes).
func validL2TPSecret(s string) bool {
	return s != "" && !strings.ContainsAny(s, " \t\r\n\"'\\")
}

// RenderChapSecrets renders /etc/ppp/chap-secrets content for the given
// users: `"name" l2tpd "password" *` per line (the server name must match
// the `name l2tpd` PPP option). Pure function — unit tested.
func RenderChapSecrets(users []l2tpCred) string {
	var b strings.Builder
	b.WriteString("# Managed by NOVA X Panel — do not edit by hand.\n")
	sorted := append([]l2tpCred(nil), users...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, u := range sorted {
		fmt.Fprintf(&b, "\"%s\" l2tpd \"%s\" *\n", u.Name, u.Password)
	}
	return b.String()
}

// ParseChapSecrets parses chap-secrets content back into credentials (used
// for round-trip verification and tests). Comment and blank lines are
// skipped; lines whose fields cannot be understood are ignored.
func ParseChapSecrets(content string) []l2tpCred {
	var out []l2tpCred
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := splitChapLine(line)
		if len(fields) < 3 {
			continue
		}
		out = append(out, l2tpCred{Name: fields[0], Password: fields[2]})
	}
	return out
}

// splitChapLine splits a chap-secrets line honouring double-quoted fields.
func splitChapLine(line string) []string {
	var fields []string
	var cur strings.Builder
	inQuote := false
	hasContent := false
	flush := func() {
		if hasContent {
			fields = append(fields, cur.String())
			cur.Reset()
			hasContent = false
		}
	}
	for _, r := range line {
		switch {
		case r == '"':
			inQuote = !inQuote
			hasContent = true
		case (r == ' ' || r == '\t') && !inQuote:
			flush()
		default:
			cur.WriteRune(r)
			hasContent = true
		}
	}
	flush()
	return fields
}

// RenderIPSecSecrets renders /etc/ipsec.secrets: the module PSK line plus
// one EAP secret per user (IKEv2 EAP-MSCHAPv2 uses the same credentials as
// L2TP's PPP layer). Pure function — unit tested.
// ipsecSecretsKeyPaths returns the managed private-key paths for the
// given IKEv2 inbounds (default + named), deduplicated and sorted.
func ipsecSecretsKeyPaths(inbounds []model.VpnInbound) []string {
	seen := map[string]bool{}
	var out []string
	for i := range inbounds {
		kp := ikev2KeyPath(&inbounds[i])
		if !seen[kp] {
			seen[kp] = true
			out = append(out, kp)
		}
	}
	sort.Strings(out)
	return out
}
func RenderIPSecSecretsWithKeys(psk string, users []l2tpCred, keyPaths []string) string {
	var b strings.Builder
	b.WriteString("# Managed by NOVA X Panel — do not edit by hand.\n")
	seen := map[string]bool{}
	for _, kp := range keyPaths {
		if kp == "" || seen[kp] {
			continue
		}
		seen[kp] = true
		fmt.Fprintf(&b, ": RSA %s\n", kp)
	}
	if psk != "" {
		fmt.Fprintf(&b, "%%any %%any : PSK \"%s\"\n", psk)
	}
	sorted := append([]l2tpCred(nil), users...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, u := range sorted {
		fmt.Fprintf(&b, "%s : EAP \"%s\"\n", u.Name, u.Password)
	}
	return b.String()
}
func RenderIPSecSecrets(psk string, users []l2tpCred) string {
	return RenderIPSecSecretsWithKeys(psk, users, []string{l2tpServerKeyPath})
}

// RenderIPSecConf renders /etc/ipsec.conf for the legacy single-inbound
// shape: one IKEv1 transport connection for L2TP and one IKEv2 EAP
// connection sharing the same user credentials. It is a thin wrapper over
// renderIPSecConfMulti with a synthetic default IKEv2 inbound and the
// legacy L2TP flag (no registry exists, so the L2TP conn is always
// rendered as before), kept so existing callers and tests stay valid.
// IKE proposals use modern parameters only (AES/SHA2/DH14+) — Apple has
// dropped DH<14, SHA1 and 3DES for IKEv1 in recent releases.
func RenderIPSecConf(remoteHost string) string {
	def := model.VpnInbound{
		Kind: model.VpnInboundKindIKEv2, Name: "ikev2",
		IsDefault: true, Enable: true,
	}
	return renderIPSecConfMulti([]model.VpnInbound{def}, nil, remoteHost, defaultL2TPSubnet, true)
}

// subnetPool derives the PPP pool addresses from the module subnet CIDR:
// the server's local address is network+1, the client pool is network+10
// .. broadcast-1 (capped at 240 addresses). Pure function — unit tested.
func subnetPool(cidr string) (localIP, rangeStart, rangeEnd string, err error) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid subnet %q: %w", cidr, err)
	}
	ip4 := ipnet.IP.To4()
	if ip4 == nil {
		return "", "", "", fmt.Errorf("subnet %q is not IPv4", cidr)
	}
	base := uint32(ip4[0])<<24 | uint32(ip4[1])<<16 | uint32(ip4[2])<<8 | uint32(ip4[3])
	ones, bits := ipnet.Mask.Size()
	if bits != 32 {
		return "", "", "", fmt.Errorf("subnet %q is not IPv4", cidr)
	}
	size := uint32(1) << (32 - ones)
	if size < 16 {
		return "", "", "", fmt.Errorf("subnet %q is too small for an L2TP pool", cidr)
	}
	toIP := func(v uint32) string {
		return net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)).String()
	}
	local := base + 1
	start := base + 10
	end := base + size - 2 // broadcast-1
	if end-start > 240 {
		end = start + 240
	}
	return toIP(local), toIP(start), toIP(end), nil
}

// RenderXl2tpdConf renders /etc/xl2tpd/xl2tpd.conf for the module subnet.
func RenderXl2tpdConf(subnet string) (string, error) {
	localIP, start, end, err := subnetPool(subnet)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`; Managed by NOVA X Panel — do not edit by hand.
[global]
ipsec saref = yes
listen-addr = 0.0.0.0

[lns default]
ip range = %s-%s
local ip = %s
require chap = yes
refuse pap = yes
require authentication = yes
name = l2tpd
pppoptfile = %s
length bit = yes
`, start, end, localIP, l2tpPPPOptionsPath), nil
}

// RenderPPPOptions renders /etc/ppp/options.xl2tpd.
func RenderPPPOptions(dns1, dns2 string) string {
	if dns1 == "" {
		dns1 = defaultL2TPDNS
	}
	var b strings.Builder
	b.WriteString("# Managed by NOVA X Panel — do not edit by hand.\n")
	b.WriteString("ipcp-accept-local\nipcp-accept-remote\nrequire-mschap-v2\n")
	fmt.Fprintf(&b, "ms-dns %s\n", dns1)
	if dns2 != "" {
		fmt.Fprintf(&b, "ms-dns %s\n", dns2)
	}
	b.WriteString("asyncmap 0\nauth\ncrtscts\nlock\nhide-password\nmodem\nname l2tpd\nproxyarp\nlcp-echo-interval 30\nlcp-echo-failure 4\nmtu 1400\nmru 1400\nnoccp\nconnect-delay 5000\n")
	return b.String()
}

// deterministicUUID derives a stable UUID-shaped identifier from a seed
// (mobileconfig payloads need UUIDs; stable ones keep re-downloads equal).
func deterministicUUID(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	h := sum[:16]
	h[6] = (h[6] & 0x0f) | 0x40 // version 4 layout
	h[8] = (h[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// GenerateMobileConfig renders a per-user Apple .mobileconfig carrying an
// L2TP VPN payload (server + username + password in the PPP dict, PSK as
// SharedSecret data in the IPSec dict, IPv4 OverridePrimary=1 so iOS routes
// all traffic over the tunnel once connected) so iOS/macOS users install
// the connection in a few taps — the L2TP analogue of the .ovpn download.
// The profile is unsigned (the panel has no Apple-issued signing cert), so
// iOS shows it as "Not Verified" on install; the contents are unaffected.
func GenerateMobileConfig(server, username, password, psk string) string {
	payloadUUID := deterministicUUID("l2tp-payload:" + server + ":" + username)
	profileUUID := deterministicUUID("l2tp-profile:" + server + ":" + username)
	pskB64 := base64.StdEncoding.EncodeToString([]byte(psk))
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>PayloadContent</key>
	<array>
		<dict>
			<key>PayloadType</key>
			<string>com.apple.vpn.managed</string>
			<key>PayloadVersion</key>
			<integer>1</integer>
			<key>PayloadIdentifier</key>
			<string>com.novapanel.l2tp.%s</string>
			<key>PayloadUUID</key>
			<string>%s</string>
			<key>UserDefinedName</key>
			<string>NOVA L2TP</string>
			<key>VPNType</key>
			<string>L2TP</string>
			<key>PPP</key>
			<dict>
				<key>AuthName</key>
				<string>%s</string>
				<key>AuthPassword</key>
				<string>%s</string>
				<key>CommRemoteAddress</key>
				<string>%s</string>
			</dict>
			<key>IPv4</key>
			<dict>
				<key>OverridePrimary</key>
				<integer>1</integer>
			</dict>
			<key>IPSec</key>
			<dict>
				<key>AuthenticationMethod</key>
				<string>SharedSecret</string>
				<key>SharedSecret</key>
				<data>%s</data>
			</dict>
		</dict>
	</array>
	<key>PayloadDisplayName</key>
	<string>NOVA L2TP</string>
	<key>PayloadIdentifier</key>
	<string>com.novapanel.profile.%s</string>
	<key>PayloadType</key>
	<string>Configuration</string>
	<key>PayloadUUID</key>
	<string>%s</string>
	<key>PayloadVersion</key>
	<integer>1</integer>
</dict>
</plist>
`, payloadUUID, payloadUUID, xmlEscape(username), xmlEscape(password), xmlEscape(server), pskB64, profileUUID, profileUUID)
}

// l2tpSessionStart is one ip-up hook record (interface <-> user binding).
type l2tpSessionStart struct {
	User      string `json:"user"`
	Interface string `json:"interface"`
	Remote    string `json:"remote"`
	Since     int64  `json:"since"` // unix seconds
}

// l2tpFinalRecord is one ip-down hook record with final interface counters.
type l2tpFinalRecord struct {
	Since     int64  `json:"since"`
	User      string `json:"user"`
	Interface string `json:"interface"`
	Rx        int64  `json:"rx"` // iface rx_bytes (user upload)
	Tx        int64  `json:"tx"` // iface tx_bytes (user download)
	At        int64  `json:"at"` // unix seconds
}

func parseL2TPSessionStart(data []byte) (*l2tpSessionStart, error) {
	var rec l2tpSessionStart
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	if rec.User == "" || rec.Interface == "" {
		return nil, errors.New("l2tp session record missing user/interface")
	}
	return &rec, nil
}

func parseL2TPFinalRecord(data []byte) (*l2tpFinalRecord, error) {
	var rec l2tpFinalRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	if rec.User == "" || rec.Interface == "" {
		return nil, errors.New("l2tp final record missing user/interface")
	}
	return &rec, nil
}

// L2TPClientInfoExt is the status client row: the shared VPNClientInfo
// shape plus the multi-inbound entitlement (IKEv2 + L2TP ids in one
// list), mirroring OpenConnectClientInfoExt. Without it the module
// page's edit form cannot display a client's current entitlement and
// its picker always opens empty.
type L2TPClientInfoExt struct {
	VPNClientInfo
	InboundIds []int `json:"inboundIds"`
}

// L2TPStatus mirrors OpenVPNStatus's JSON shape for the module page.
type L2TPStatus struct {
	Installed        bool                  `json:"installed"`
	Running          bool                  `json:"running"`
	Subnet           string                `json:"subnet"`
	DirectIP         string                `json:"direct_ip"`
	RemoteHost       string                `json:"remote_host"`
	PSK              string                `json:"psk"`
	TotalClients     int                   `json:"total_clients"`
	OnlineClients    int                   `json:"online_clients"`
	TotalUp          int64                 `json:"total_up"`
	TotalDown        int64                 `json:"total_down"`
	TotalUsed        int64                 `json:"total_used"`
	TotalUsedStr     string                `json:"total_used_str"`
	TotalUpStr       string                `json:"total_up_str"`
	TotalDownStr     string                `json:"total_down_str"`
	ConnectedClients []L2TPConnectedClient `json:"connected_clients"`
	Clients          []L2TPClientInfoExt   `json:"clients"`
	AdminStats       []OpenVPNAdminUsage   `json:"admin_stats"`
}

// L2TPService manages the strongSwan + xl2tpd + pppd stack, its users and
// (approximate) accounting.
type L2TPService struct {
	lock sync.Mutex
}

func NewL2TPService() *L2TPService {
	return &L2TPService{}
}

// Settings exposes the module settings to the controller layer.
func (s *L2TPService) Settings() L2TPSettings {
	return loadL2TPSettings()
}

func (s *L2TPService) isInstalled() bool {
	if _, err := os.Stat(l2tpIPSecConfPath); err == nil {
		if _, err := exec.LookPath("xl2tpd"); err == nil {
			return true
		}
		if _, err := os.Stat("/usr/sbin/xl2tpd"); err == nil {
			return true
		}
	}
	return false
}

func (s *L2TPService) isRunning() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for _, unit := range []string{"xl2tpd.service", "xl2tpd"} {
		out, err := execModulePrivileged(ctx, "systemctl", "is-active", unit)
		if err == nil && strings.TrimSpace(string(out)) == "active" {
			return true
		}
	}
	return false
}

// eligibleL2TPUserRows returns the user rows that may authenticate right
// now: enabled, not expired, not over their own quota, not combined-blocked.
func eligibleL2TPUserRows(db *gorm.DB, nowMs int64) []model.L2TPUser {
	var users []model.L2TPUser
	if err := db.Find(&users).Error; err != nil {
		return nil
	}
	var out []model.L2TPUser
	for _, u := range users {
		if !u.Enable || u.CombinedBlock {
			continue
		}
		if u.ExpiryTime > 0 && nowMs >= u.ExpiryTime {
			continue
		}
		if u.TotalGB > 0 && u.Up+u.Down >= u.TotalGB*1024*1024*1024 {
			continue
		}
		if !validL2TPSecret(u.Password) {
			continue
		}
		out = append(out, u)
	}
	return out
}

// eligibleL2TPUsers returns the credential pairs that may authenticate right
// now (see eligibleL2TPUserRows).
func eligibleL2TPUsers(db *gorm.DB, nowMs int64) []l2tpCred {
	var creds []l2tpCred
	for _, u := range eligibleL2TPUserRows(db, nowMs) {
		creds = append(creds, l2tpCred{Name: u.Name, Password: u.Password})
	}
	return creds
}

// SyncSecrets re-renders chap-secrets and ipsec.secrets from the DB.
// pppd re-reads chap-secrets at every login, so changes apply to the next
// connection with no reload; ipsec.secrets is refreshed via rereadsecrets.
//
// fixed13 class C-4: after the secrets refresh, the configured conns are
// (re)loaded via stroke `ipsec reload`. rereadsecrets alone never loads
// conns — conn loading otherwise happens only at daemon start/reload, so
// on a host where panel-driven daemon restarts fail, charon could run
// indefinitely with zero conns loaded while ipsec.conf on disk was
// complete (every IKE attempt: "no IKE config found"). `reload` (not
// `update`) is used because it re-reads the whole ipsec.conf and loads
// every configured conn, including ones `update` would skip as unchanged
// but which were never loaded; it does not drop established SAs. This
// function is the shared funnel for every IPsec sync entry point —
// ResyncDaemon (inbound add/update/delete/clone) and the queued
// executeIPSecClientSyncTask both end here — so the reload is inherited
// by all of them. A reload failure surfaces as a sync failure so the
// durable queue retries: the sync is not done until conns are loaded.
func (s *L2TPService) SyncSecrets() error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	rows := eligibleL2TPUserRows(db, time.Now().UnixMilli())

	// Entitlement-aware filtering: chap-secrets (PPP auth) only carries
	// users entitled to the L2TP inbound; ipsec.secrets EAP lines carry
	// users entitled to at least one enabled IKEv2 inbound OR the L2TP
	// inbound. When the registry has no IPsec inbounds yet (pre-migration
	// DBs, unit tests), every eligible user is rendered, as before. A
	// DISABLED L2TP inbound entitles nobody (defect 3b): its users lose
	// both their chap line and their EAP line through it, so new L2TP
	// dials fail even before the conn removal takes effect.
	inboundSvc := NewVpnInboundService()
	allInbounds, _ := inboundSvc.ListInbounds("")
	ikev2Inbounds, l2tpInbound := loadIPSecInbounds()
	hasRegistry := hasIPSecRegistry()
	l2tpServing := l2tpInbound != nil && l2tpInbound.Enable

	var chapCreds []l2tpCred
	var eapUsers []model.L2TPUser
	for _, u := range rows {
		entitledL2TP := !hasRegistry
		entitledIPSec := !hasRegistry
		if hasRegistry {
			if l2tpServing && UserEntitledTo(u.InboundIds, l2tpInbound, allInbounds) {
				entitledL2TP = true
				entitledIPSec = true
			}
			for i := range ikev2Inbounds {
				if UserEntitledTo(u.InboundIds, &ikev2Inbounds[i], allInbounds) {
					entitledIPSec = true
					break
				}
			}
		}
		if entitledL2TP {
			chapCreds = append(chapCreds, l2tpCred{Name: u.Name, Password: u.Password})
		}
		if entitledIPSec {
			eapUsers = append(eapUsers, u)
		}
	}

	chapPath := getL2TPChapSecretsPath()
	if err := os.MkdirAll(filepath.Dir(chapPath), 0755); err != nil {
		return err
	}
	if err := writeModuleConfigFile(chapPath, []byte(RenderChapSecrets(chapCreds)), 0600); err != nil {
		return fmt.Errorf("write chap-secrets: %w", err)
	}

	// ipsec.secrets carries the L2TP PSK and every IKEv2 EAP credential:
	// if this write (or the strongSwan reload) fails, authentication
	// cannot work, so the failure MUST surface to the caller — an earlier
	// version of this code swallowed it and the API reported success
	// while strongSwan kept running with stale (or no) secrets.
	secretsPath := getL2TPIPSecSecretsPath()
	if err := os.MkdirAll(filepath.Dir(secretsPath), 0755); err != nil {
		return err
	}
	secrets := RenderIPSecSecretsMultiForInbounds(effectiveL2TPPSK(l2tpInbound), eapUsers, ikev2Inbounds)
	if err := writeModuleConfigFile(secretsPath, []byte(secrets), 0600); err != nil {
		return fmt.Errorf("write ipsec.secrets: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if out, err := execModulePrivileged(ctx, "ipsec", "rereadsecrets"); err != nil {
		if _, lookErr := exec.LookPath("ipsec"); lookErr != nil {
			// strongSwan is not installed on this host yet: the files
			// are rendered and will be picked up when the stack is
			// installed, so a failed reload is not an error — but it
			// must not pass unnoticed either.
			logger.Warningf("l2tp: ipsec.secrets written but strongSwan is not installed, skipping rereadsecrets: %v", err)
			return nil
		}
		return fmt.Errorf("reload ipsec.secrets (rereadsecrets): %w (%s)", err, strings.TrimSpace(string(out)))
	}
	// fixed13 class C-4: load/reload the configured conns (see the
	// SyncSecrets doc comment). A failure here must surface exactly like
	// a rereadsecrets failure — never a log-only swallow.
	reloadCtx, reloadCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer reloadCancel()
	if out, err := execModulePrivileged(reloadCtx, "ipsec", "reload"); err != nil {
		if _, lookErr := exec.LookPath("ipsec"); lookErr != nil {
			logger.Warningf("l2tp: ipsec.secrets written but strongSwan is not installed, skipping conn reload: %v", err)
			return nil
		}
		return fmt.Errorf("reload ipsec connections (reload): %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CanManageClient enforces the caller's scope against one client row.
func (s *L2TPService) CanManageClient(scope L2TPAccessScope, name string) error {
	db := database.GetDB()
	owner := -1
	if db != nil {
		var user model.L2TPUser
		if err := db.Where("name = ?", name).First(&user).Error; err == nil {
			owner = user.OwnerAdminId
		}
	}
	return canManageModuleClient(scope, name, owner, "L2TP")
}

func (s *L2TPService) GetStatus(scopes ...L2TPAccessScope) (*L2TPStatus, error) {
	s.lock.Lock()
	defer s.lock.Unlock()

	scope := L2TPAccessScope{Mode: 2, IsOwner: true}
	if len(scopes) > 0 {
		scope = scopes[0]
	}
	st := loadL2TPSettings()

	status := &L2TPStatus{
		Installed:        s.isInstalled(),
		Subnet:           effectiveL2TPSubnet(l2tpInboundForStatus(), st.Subnet),
		DirectIP:         detectServerIP(),
		RemoteHost:       st.RemoteHost,
		PSK:              st.PSK,
		ConnectedClients: []L2TPConnectedClient{},
		Clients:          []L2TPClientInfoExt{},
		AdminStats:       []OpenVPNAdminUsage{},
	}
	if status.Installed {
		status.Running = s.isRunning()
	}

	db := database.GetDB()
	if db == nil {
		return status, nil
	}

	// Live sessions from accounting rows (ended = false).
	var liveRows []model.L2TPSession
	_ = db.Where("ended = ?", false).Find(&liveRows).Error
	onlineIPs := map[string][]string{}
	liveByName := map[string][]model.L2TPSession{}
	for _, row := range liveRows {
		key := strings.ToLower(row.Name)
		liveByName[key] = append(liveByName[key], row)
		addr := row.RemoteIp
		if addr == "" {
			addr = row.Interface
		}
		onlineIPs[key] = append(onlineIPs[key], addr)
		status.ConnectedClients = append(status.ConnectedClients, L2TPConnectedClient{
			CommonName:     row.Name,
			RealAddress:    row.RemoteIp,
			BytesReceived:  FormatBytes(row.LastRx),
			BytesSent:      FormatBytes(row.LastTx),
			ConnectedSince: strconv.FormatInt(row.ConnectedAt, 10),
		})
	}
	status.OnlineClients = len(liveByName)

	var users []model.L2TPUser
	q := db.Model(&model.L2TPUser{})
	if scope.Mode == 1 && !scope.IsOwner {
		q = q.Where("owner_admin_id = ?", scope.AdminID)
	} else if scope.Mode == 0 && !scope.IsOwner {
		q = q.Where("1 = 0")
	}
	if err := q.Order("id ASC").Find(&users).Error; err != nil {
		return status, err
	}

	adminNames := adminUsernamesById()
	ovpnSvc := NewOpenVPNService()
	nowMs := time.Now().UnixMilli()
	adminAgg := map[int]*OpenVPNAdminUsage{}
	for _, u := range users {
		status.TotalUp += u.Up
		status.TotalDown += u.Down
		info := moduleClientInfo(u.Name, u.Password, u.Enable, u.TotalGB, u.ExpiryTime, u.LimitIP,
			u.Up, u.Down, u.CreatedAt, u.OwnerAdminId, adminNames[u.OwnerAdminId], u.SubId,
			ovpnSvc.BuildClientSubUrl(u.SubId), onlineIPs, nowMs)
		ext := L2TPClientInfoExt{VPNClientInfo: info, InboundIds: model.ParseInboundIds(u.InboundIds)}
		if ext.InboundIds == nil {
			ext.InboundIds = []int{}
		}
		if rows, ok := liveByName[strings.ToLower(u.Name)]; ok && len(rows) > 0 && rows[0].ConnectedAt > 0 {
			ext.Since = time.Unix(rows[0].ConnectedAt, 0).Format("2006-01-02 15:04:05")
		}
		status.Clients = append(status.Clients, ext)

		agg, ok := adminAgg[u.OwnerAdminId]
		if !ok {
			agg = &OpenVPNAdminUsage{AdminID: u.OwnerAdminId, Username: adminNames[u.OwnerAdminId]}
			adminAgg[u.OwnerAdminId] = agg
		}
		agg.ClientCount++
		agg.TotalUp += u.Up
		agg.TotalDown += u.Down
		if _, online := liveByName[strings.ToLower(u.Name)]; online {
			agg.OnlineCount++
		}
	}
	status.TotalClients = len(users)
	status.TotalUsed = status.TotalUp + status.TotalDown
	status.TotalUsedStr = FormatBytes(status.TotalUsed)
	status.TotalUpStr = FormatBytes(status.TotalUp)
	status.TotalDownStr = FormatBytes(status.TotalDown)

	adminIds := make([]int, 0, len(adminAgg))
	for id := range adminAgg {
		adminIds = append(adminIds, id)
	}
	sort.Ints(adminIds)
	for _, id := range adminIds {
		agg := adminAgg[id]
		agg.TotalUsed = agg.TotalUp + agg.TotalDown
		agg.TrafficUsedStr = FormatBytes(agg.TotalUsed)
		var adminUser model.User
		if err := db.Where("id = ?", id).First(&adminUser).Error; err == nil {
			applyAdminQuotaStats(agg, &adminUser)
		}
		status.AdminStats = append(status.AdminStats, *agg)
	}
	return status, nil
}

// AddClient creates the DB row for a new L2TP/IKEv2 user and re-renders the
// secrets files.
func (s *L2TPService) AddClient(name string, password string, totalGB int64, expiryTime int64, limitIP int, ownerAdminId ...int) error {
	return s.addClientInternal(name, password, totalGB, expiryTime, limitIP, "", "", ownerAdminId...)
}

// AddClientWithSub creates (or refreshes) the user bound to a subscription
// identity — the shape the panel's client service uses for combined accounts.
func (s *L2TPService) AddClientWithSub(name string, password string, totalGB int64, expiryTime int64, limitIP int, subId string, email string, ownerAdminId ...int) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var existing model.L2TPUser
	found := false
	if subId != "" && db.Where("sub_id = ?", subId).First(&existing).Error == nil && existing.Id > 0 {
		found = true
	} else if email != "" && db.Where("email = ?", email).First(&existing).Error == nil && existing.Id > 0 {
		found = true
	} else if name != "" && db.Where("name = ?", name).First(&existing).Error == nil && existing.Id > 0 {
		found = true
	}
	if found {
		existing.Enable = true
		existing.TotalGB = totalGB
		existing.ExpiryTime = expiryTime
		if password != "" {
			if !validL2TPSecret(password) {
				return errors.New("password must not contain spaces, quotes or backslashes (chap-secrets limitation)")
			}
			existing.Password = password
		}
		if subId != "" {
			existing.SubId = subId
		}
		if email != "" {
			existing.Email = email
		}
		if err := db.Save(&existing).Error; err != nil {
			return err
		}
		return EnqueueModuleClientSync(model.VpnInboundKindL2TP, existing.Name, false)
	}
	return s.addClientInternal(name, password, totalGB, expiryTime, limitIP, subId, email, ownerAdminId...)
}

func (s *L2TPService) addClientInternal(name string, password string, totalGB int64, expiryTime int64, limitIP int, subId string, email string, ownerAdminId ...int) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	password = strings.TrimSpace(password)
	if !validClientNameRegexp.MatchString(name) {
		name = SanitizeOpenVPNClientName(name, subId)
	}
	if password == "" {
		password = RandomOpenVPNSubId()
	}
	if !validL2TPSecret(password) {
		return errors.New("password must not contain spaces, quotes or backslashes (chap-secrets limitation)")
	}

	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var count int64
	db.Model(&model.L2TPUser{}).Where("name = ?", name).Count(&count)
	if count > 0 {
		return fmt.Errorf("client '%s' already exists in database", name)
	}

	uOwner := 0
	if len(ownerAdminId) > 0 {
		uOwner = ownerAdminId[0]
	}
	if adminDataLimitReached(uOwner) {
		return errors.New("سهمیه ترافیک مجاز این ادمین به پایان رسیده است و امکان ساخت کلاینت جدید وجود ندارد")
	}

	user := &model.L2TPUser{
		Name:         name,
		Password:     password,
		Enable:       true,
		TotalGB:      totalGB,
		ExpiryTime:   expiryTime,
		LimitIP:      limitIP,
		OwnerAdminId: uOwner,
		SubId:        subId,
		Email:        email,
	}
	if user.SubId == "" {
		user.SubId = RandomOpenVPNSubId()
	}
	if err := createLinkedVPNUser(db, user, subId); err != nil {
		return err
	}
	// Fresh user: baseline the entitled set at zero.
	initVpnUserBaselines(vpnBaselineUserIPsec, "", user.Name, user.InboundIds)
	// fixed12: secrets convergence (incl. the rereadsecrets reload)
	// moves to the durable client-sync queue; the row already landed,
	// so a wedged reload must not fail the create.
	return EnqueueModuleClientSync(model.VpnInboundKindL2TP, user.Name, false)
}

// UpdateClient updates limits/password/enable state and re-renders secrets.
func (s *L2TPService) UpdateClient(name string, password string, totalGB int64, expiryTime int64, limitIP int, enable bool) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.L2TPUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}
	if password != "" {
		if !validL2TPSecret(password) {
			return errors.New("password must not contain spaces, quotes or backslashes (chap-secrets limitation)")
		}
		user.Password = password
	}
	user.TotalGB = totalGB
	user.ExpiryTime = expiryTime
	user.LimitIP = limitIP
	user.Enable = enable
	if err := db.Save(&user).Error; err != nil {
		return err
	}
	// fixed12: secrets convergence + the disable path's session kill
	// move to the durable client-sync queue.
	return EnqueueModuleClientSync(model.VpnInboundKindL2TP, user.Name, !enable)
}

// ResetClientTraffic zeroes the user's counters and session bookkeeping.
func (s *L2TPService) ResetClientTraffic(name string) error {
	name = strings.TrimSpace(name)
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.L2TPUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}
	if err := db.Model(&user).Updates(map[string]any{"up": 0, "down": 0}).Error; err != nil {
		return err
	}
	_ = db.Where("name = ?", name).Delete(&model.L2TPSession{}).Error
	return nil
}

// DeleteClient kills live sessions, removes session rows and the DB row,
// then re-renders the secrets files (which drops the user's lines).
func (s *L2TPService) DeleteClient(name string) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.L2TPUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}
	_ = db.Where("name = ?", name).Delete(&model.L2TPSession{}).Error
	if err := db.Delete(&user).Error; err != nil {
		return err
	}
	// fixed12: the session kill + secrets re-render (which drops the
	// user's lines) are the queued task's job.
	return EnqueueModuleClientSync(model.VpnInboundKindL2TP, name, true)
}

// FindUserBySubIdOrEmail resolves a subscription identity to the L2TP user.
func (s *L2TPService) FindUserBySubIdOrEmail(id string) (*model.L2TPUser, error) {
	var user model.L2TPUser
	db := database.GetDB()
	if err := db.Where("sub_id = ?", id).First(&user).Error; err == nil && user.Id > 0 {
		return &user, nil
	}
	if err := db.Where("name = ? OR email = ?", id, id).First(&user).Error; err == nil && user.Id > 0 {
		return &user, nil
	}
	return nil, errors.New("l2tp user not found")
}

// GenerateMobileConfig renders the Apple profile for one user from the
// current module settings.
func (s *L2TPService) GenerateMobileConfig(user *model.L2TPUser) (string, error) {
	st := loadL2TPSettings()
	_, l2tpInbound := loadIPSecInbounds()
	psk := effectiveL2TPPSK(l2tpInbound)
	if psk == "" {
		return "", errors.New("L2TP PSK is not configured")
	}
	server := st.remoteHost()
	if l2tpInbound != nil && strings.TrimSpace(l2tpInbound.RemoteHost) != "" {
		server = strings.TrimSpace(l2tpInbound.RemoteHost)
	}
	if addr, _, _, ok := VpnInboundHostOverride(l2tpInbound); ok {
		server = addr
	}
	return GenerateMobileConfig(server, user.Name, user.Password, psk), nil
}

// readIfaceCounters reads rx/tx bytes for one network interface.
func readIfaceCounters(iface string) (rx, tx int64, err error) {
	read := func(name string) (int64, error) {
		data, err := os.ReadFile(filepath.Join(l2tpSysNetDir, iface, "statistics", name))
		if err != nil {
			return 0, err
		}
		return strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	}
	rx, err = read("rx_bytes")
	if err != nil {
		return 0, 0, err
	}
	tx, err = read("tx_bytes")
	return rx, tx, err
}

// processFinalRecords drains ip-down records: each carries the session's
// final interface counters, so only the not-yet-counted remainder is added.
func (s *L2TPService) processFinalRecords(db *gorm.DB) {
	entries, err := os.ReadDir(l2tpFinalDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(l2tpFinalDir(), e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		rec, err := parseL2TPFinalRecord(data)
		if err != nil {
			_ = os.Remove(path)
			continue
		}
		err = commitVPNFinal(db, path, data, func(tx *gorm.DB) error {
			var row model.L2TPSession
			query := tx.Where("LOWER(name) = ? AND interface = ?", strings.ToLower(rec.User), rec.Interface)
			if rec.Since > 0 {
				query = query.Where("connected_at = ?", rec.Since)
			} else if rec.At > 0 {
				query = query.Where("connected_at <= ?", rec.At)
			}
			err := query.Order("connected_at DESC, id DESC").First(&row).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if err := addVPNBytes(tx, &model.L2TPUser{}, rec.User, max(0, rec.Rx-row.LastRx), max(0, rec.Tx-row.LastTx)); err != nil {
				return err
			}
			if row.Id != 0 {
				return tx.Delete(&row).Error
			}
			return nil
		})
		if err != nil {
			logger.Errorf("l2tp: final accounting failed: %v", err)
			continue
		}
		startPath := filepath.Join(l2tpSessionsDir(), rec.Interface+".json")
		if raw, err := os.ReadFile(startPath); err == nil {
			if start, err := parseL2TPSessionStart(raw); err == nil && start.User == rec.User && ((rec.Since > 0 && start.Since == rec.Since) || (rec.Since == 0 && start.Since <= rec.At)) {
				_ = os.Remove(startPath)
			}
		}
	}
}

// SyncAccounting folds PPP interface counters into user totals. Finals are
// processed first so a just-ended session is never double counted.
func (s *L2TPService) SyncAccounting() error {
	l2tpTrafficMu.Lock()
	defer l2tpTrafficMu.Unlock()

	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}

	s.processFinalRecords(db)
	drainIKEv2Finals(db)

	// IKEv2 sessions never touch PPP: fold their statusall counters too
	// (approximate, poll-delta based — see syncIKEv2Sessions).
	s.syncIKEv2Sessions(db)

	entries, err := os.ReadDir(l2tpSessionsDir())
	if err != nil {
		// No sessions directory yet (module unused) — still reconcile rows
		// whose start records disappeared without a final (hook failure).
		entries = nil
	}
	nowMs := time.Now().UnixMilli()
	seenIfaces := map[string]bool{}

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(l2tpSessionsDir(), e.Name()))
		if err != nil {
			continue
		}
		rec, err := parseL2TPSessionStart(data)
		if err != nil {
			continue
		}
		seenIfaces[rec.Interface] = true
		rx, tx, err := readIfaceCounters(rec.Interface)
		if err != nil {
			continue // interface already gone; the final record (or the
			// stale-row sweep below) settles this session
		}

		if err := db.Transaction(func(dbtx *gorm.DB) error {
			var row model.L2TPSession
			err := dbtx.Where("interface = ? AND connected_at = ? AND name = ?", rec.Interface, rec.Since, rec.User).First(&row).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				row = model.L2TPSession{Name: rec.User, Interface: rec.Interface, RemoteIp: rec.Remote, ConnectedAt: rec.Since}
			} else if err != nil {
				return err
			}
			if err := addVPNBytes(dbtx, &model.L2TPUser{}, rec.User, counterDelta(row.LastRx, rx), counterDelta(row.LastTx, tx)); err != nil {
				return err
			}
			row.LastRx, row.LastTx, row.UpdatedAt = rx, tx, nowMs
			row.Ended = false
			row.EndedAt = 0
			return dbtx.Save(&row).Error
		}); err != nil {
			return err
		}
	}

	// Rows whose start record vanished without a final record (ip-down ran
	// but could not read counters, or the hook failed): mark ended; drop
	// after 24h like the OpenConnect spool window.
	var rows []model.L2TPSession
	_ = db.Where("ended = ?", false).Find(&rows).Error
	for i := range rows {
		if strings.HasPrefix(rows[i].Interface, "ikev2:") {
			continue // IKEv2 rows are reconciled by syncIKEv2Sessions above
		}
		if !seenIfaces[rows[i].Interface] {
			_ = db.Model(&rows[i]).Updates(map[string]any{"ended": true, "ended_at": nowMs}).Error
		}
	}
	cutoff := time.Now().Add(-24 * time.Hour).UnixMilli()
	_ = db.Where("ended = ? AND ended_at > 0 AND ended_at < ?", true, cutoff).
		Delete(&model.L2TPSession{}).Error
	return nil
}

// killPPPDForInterface terminates the pppd owning one PPP interface:
// its pid file first, then a process-table match as fallback. Best
// effort; a missing/dead pppd is not an error.
func killPPPDForInterface(ctx context.Context, iface string) {
	killed := false
	for _, pidFile := range []string{
		filepath.Join("/var/run", iface+".pid"),
		filepath.Join("/var/run", "ppp-"+iface+".pid"),
	} {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 0 {
			continue
		}
		if _, err := execModulePrivileged(ctx, "kill", strconv.Itoa(pid)); err == nil {
			killed = true
		}
	}
	if !killed {
		// Fallback: pppd titles its process "pppd:<iface>" via the
		// linkname; match on the interface in the process table.
		_, _ = execModulePrivileged(ctx, "pkill", "-f", "pppd.*"+iface)
	}
}

// l2tpSpoolSessions lists the live PPP sessions the ip-up hook recorded
// (interface -> user), regardless of whether SyncAccounting has created
// a DB row for them yet. It is the row-independent view of live L2TP
// sessions.
func l2tpSpoolSessions() []l2tpSessionStart {
	entries, err := os.ReadDir(l2tpSessionsDir())
	if err != nil {
		return nil
	}
	var out []l2tpSessionStart
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(l2tpSessionsDir(), e.Name()))
		if err != nil {
			continue
		}
		rec, err := parseL2TPSessionStart(data)
		if err != nil {
			continue
		}
		out = append(out, *rec)
	}
	return out
}

// l2tpSpoolInterfacesForUser returns the PPP interfaces the ip-up hook
// recorded for one user (case-insensitive). Pure over the spool dir —
// unit tested via the spool-base override.
func l2tpSpoolInterfacesForUser(name string) []string {
	var out []string
	for _, rec := range l2tpSpoolSessions() {
		if strings.EqualFold(rec.User, name) {
			out = append(out, rec.Interface)
		}
	}
	return out
}

// KillClient terminates the user's live PPP sessions (killing pppd tears
// down both the PPP session and, via xl2tpd, the L2TP session). It kills
// by DB row AND, as a row-independent fallback (defect 3a), by the
// ip-up hook's spool records: a session whose row does not exist yet
// (SyncAccounting has not run since it started) or was deleted ahead of
// the kill (DeleteClient deletes rows before queueing the kill) is
// still terminated, because the spool record binds its interface to
// the user. A session started before the hooks existed has neither a
// row nor a spool record, and nothing else attributes a PPP interface
// to a user precisely — it is left alone rather than risking an
// unrelated session. IKEv2 SAs are not touched here: their rows carry
// the "ikev2:" interface prefix and are torn down by
// syncIKEv2Sessions when the user becomes ineligible.
func (s *L2TPService) KillClient(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	db := database.GetDB()
	if db == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var rows []model.L2TPSession
	_ = db.Where("LOWER(name) = ? AND ended = ? AND interface NOT LIKE ?", strings.ToLower(name), false, "ikev2:%").Find(&rows).Error
	for _, row := range rows {
		killPPPDForInterface(ctx, row.Interface)
		_ = db.Model(&row).Updates(map[string]any{"ended": true, "ended_at": time.Now().UnixMilli()}).Error
	}
	for _, iface := range l2tpSpoolInterfacesForUser(name) {
		killPPPDForInterface(ctx, iface)
	}
	return nil
}

// KillAllL2TPClients terminates every live L2TP PPP session, for every
// user — the enforcement half of disabling the L2TP inbound (defect
// 3b). IKEv2 SAs are untouched: their session rows carry the "ikev2:"
// prefix and are never PPP sessions (cross-kind isolation).
func (s *L2TPService) KillAllL2TPClients() {
	db := database.GetDB()
	if db == nil {
		return
	}
	seen := map[string]bool{}
	var rows []model.L2TPSession
	_ = db.Where("ended = ? AND interface NOT LIKE ?", false, "ikev2:%").Find(&rows).Error
	for _, row := range rows {
		key := strings.ToLower(row.Name)
		if !seen[key] {
			seen[key] = true
			_ = s.KillClient(row.Name)
		}
	}
	for _, rec := range l2tpSpoolSessions() {
		key := strings.ToLower(rec.User)
		if !seen[key] {
			seen[key] = true
			_ = s.KillClient(rec.User)
		}
	}
}

// SyncTrafficAndEnforceLimits is the module job body: accounting, then
// eligibility re-render of the secrets files (which blocks new logins for
// disabled/expired/over-quota/combined-blocked users), then killing live
// sessions of ineligible users and enforcing per-user session caps.
func (s *L2TPService) SyncTrafficAndEnforceLimits() {
	// Repair the accounting hooks first: without them SyncAccounting
	// below has no session starts to fold, so L2TP sessions never
	// appear online and their counters stay frozen. Best-effort and
	// logged — a hook failure must not stop the accounting pass.
	// This body also runs once, immediately, at panel start (the L2TP
	// job is kicked from startTask), so a deployed build repairs a
	// hook-less host with no admin action.
	s.ensureL2TPAccountingHooksBestEffort()
	if err := s.SyncAccounting(); err != nil {
		logger.Errorf("l2tp: traffic accounting sync failed: %v", err)
	}
	if err := s.SyncSecrets(); err != nil {
		// The job has no API caller to report to, so the log is the
		// surface: a failed secrets sync means strongSwan/pppd keep
		// authenticating against stale files and must be visible.
		logger.Errorf("l2tp: secrets sync failed: %v", err)
	}

	db := database.GetDB()
	if db == nil {
		return
	}
	eligible := map[string]bool{}
	for _, c := range eligibleL2TPUsers(db, time.Now().UnixMilli()) {
		eligible[strings.ToLower(c.Name)] = true
	}
	// A disabled L2TP inbound serves no session at all, whatever the
	// user's own eligibility (defect 3b backstop: ResyncDaemon kills
	// live sessions at disable time, the job repeats the sweep until
	// none remain).
	l2tpDown := l2tpInboundDisabled()
	var rows []model.L2TPSession
	_ = db.Where("ended = ?", false).Find(&rows).Error
	byUser := map[string][]model.L2TPSession{}
	for _, row := range rows {
		key := strings.ToLower(row.Name)
		if !eligible[key] || (l2tpDown && !strings.HasPrefix(row.Interface, "ikev2:")) {
			_ = s.KillClient(row.Name)
			continue
		}
		byUser[key] = append(byUser[key], row)
	}
	// Row-less live sessions (hook record exists, DB row not yet
	// created or deleted ahead of the kill): kill them too when their
	// user is ineligible or the L2TP inbound is down.
	for _, rec := range l2tpSpoolSessions() {
		key := strings.ToLower(rec.User)
		if !eligible[key] || l2tpDown {
			_ = s.KillClient(rec.User)
		}
	}
	// Per-user concurrent session caps.
	var users []model.L2TPUser
	_ = db.Where("limit_ip > 0").Find(&users).Error
	for _, u := range users {
		sessions := byUser[strings.ToLower(u.Name)]
		if len(sessions) <= u.LimitIP {
			continue
		}
		sort.Slice(sessions, func(i, j int) bool { return sessions[i].ConnectedAt < sessions[j].ConnectedAt })
		for _, extra := range sessions[u.LimitIP:] {
			_ = db.Model(&extra).Updates(map[string]any{"ended": true, "ended_at": time.Now().UnixMilli()}).Error
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			for _, pidFile := range []string{
				filepath.Join("/var/run", extra.Interface+".pid"),
				filepath.Join("/var/run", "ppp-"+extra.Interface+".pid"),
			} {
				if data, err := os.ReadFile(pidFile); err == nil {
					if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
						_, _ = execModulePrivileged(ctx, "kill", strconv.Itoa(pid))
					}
				}
			}
			cancel()
		}
	}
}

// writeDaemonConfigs renders ipsec.conf, xl2tpd.conf and PPP options from
// the current settings + inbound registry (secrets files are SyncSecrets'
// job). ipsec.conf is the multi render: one conn per enabled IKEv2 inbound
// plus the single L2TP conn; each IKEv2 inbound's cert is ensured.
func (s *L2TPService) writeDaemonConfigs() error {
	st := loadL2TPSettings()
	ikev2Inbounds, l2tpInbound := loadIPSecInbounds()
	// The legacy single render applies only when no IPsec registry rows
	// exist at all; a registry holding only disabled rows still takes
	// the multi path, so a disabled inbound renders no conn instead of
	// being resurrected by the legacy fallback.
	var conf string
	if hasIPSecRegistry() {
		conf = RenderIPSecConfMultiWithPool(ikev2Inbounds, l2tpInbound, st.remoteHost(), st.Subnet)
		for i := range ikev2Inbounds {
			_ = s.ensureIKEv2InboundCert(&ikev2Inbounds[i]) // best effort
		}
	} else {
		conf = RenderIPSecConf(st.remoteHost())
	}
	if err := os.WriteFile(l2tpIPSecConfPath, []byte(conf), 0644); err != nil {
		return err
	}
	xl, err := RenderXl2tpdConf(effectiveL2TPSubnet(l2tpInbound, st.Subnet))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l2tpXl2tpdConfPath), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(l2tpXl2tpdConfPath, []byte(xl), 0644); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l2tpPPPOptionsPath), 0755); err != nil {
		return err
	}
	dns1, dns2 := st.DNS1, st.DNS2
	if l2tpInbound != nil {
		if is := ParseL2tpInboundSettings(l2tpInbound); is.DNS1 != "" {
			dns1 = is.DNS1
			if is.DNS2 != "" {
				dns2 = is.DNS2
			}
		}
	}
	return os.WriteFile(l2tpPPPOptionsPath, []byte(RenderPPPOptions(dns1, dns2)), 0644)
}

// renderL2TPIPUpHook renders the pppd ip-up accounting hook: at session
// start it binds the interface (pppN) to the authenticated user in a
// spool record SyncAccounting folds into user totals and session rows.
// renderL2TPIPDownHook renders the ip-down finalizer: it reads the
// interface counters one last time and drops the session's final record
// (plus the start record). Both are pure functions of the spool base so
// tests can pin the exact bytes pppd will run; the spool fields must keep
// matching parseL2TPSessionStart / parseL2TPFinalRecord.
func renderL2TPIPUpHook() string {
	return fmt.Sprintf(`#!/bin/sh
# NOVA X Panel: L2TP accounting hook. pppd runs this at session start with
# $1=interface, $5=peer (tunnel) address and $PEERNAME=authenticated user.
[ -n "$PEERNAME" ] || exit 0
mkdir -p %[1]s
f="%[1]s/$1.json"
printf '{"user":"%%s","interface":"%%s","remote":"%%s","since":%%s}' "$PEERNAME" "$1" "$5" "$(date +%%s)" > "$f.tmp" && mv "$f.tmp" "$f"
exit 0
`, l2tpSessionsDir())
}

func renderL2TPIPDownHook() string {
	return fmt.Sprintf(`#!/bin/sh
# NOVA X Panel: pppd exports its final session counters to ip-down.
# A late read of the interface is only a fallback: it may already be gone.
[ -n "$PEERNAME" ] || exit 0
mkdir -p %[1]s
since=$(sed -n 's/.*"since":\([0-9]*\).*/\1/p' "%[2]s/$1.json" 2>/dev/null)
counter() {
    value=$1
    case "$value" in
        ''|*[!0-9]*) value=$(cat "$2" 2>/dev/null) ;;
    esac
    case "$value" in
        ''|*[!0-9]*) echo 0 ;;
        *) value=$(printf '%%s' "$value" | sed 's/^0*//'); echo "${value:-0}" ;;
    esac
}
RX=$(counter "$BYTES_RCVD" "%[3]s/$1/statistics/rx_bytes")
TX=$(counter "$BYTES_SENT" "%[3]s/$1/statistics/tx_bytes")
f="%[1]s/$1-$(date +%%s)-$$.json"
if printf '{"user":"%%s","interface":"%%s","since":%%s,"rx":%%s,"tx":%%s,"at":%%s}' "$PEERNAME" "$1" "${since:-0}" "$RX" "$TX" "$(date +%%s)" > "$f.tmp" && mv "$f.tmp" "$f"; then
    rm -f "%[2]s/$1.json"
fi
exit 0
`, l2tpFinalDir(), l2tpSessionsDir(), l2tpSysNetDir)
}

// EnsureL2TPAccountingHooks installs (or repairs) the pppd ip-up/ip-down
// accounting hooks and the spool directories, idempotently: a hook whose
// on-disk bytes already match the rendered content is left untouched
// (only its executable bit is re-asserted), anything missing or drifted
// is (re)written. Without these hooks pppd records no session starts, so
// SyncAccounting has nothing to bind pppN to a user — no l2_tp_sessions
// rows, no live L2TP sessions, no L2TP counters, and nothing for
// KillClient to kill.
//
// The hooks used to be written only by AutoInstallL2TP, so any panel
// whose L2TP stack predates them (or lost them to a reinstall /
// restore) never got them. Ensure is therefore invoked from every path
// that (re)syncs the stack — the periodic job body (which also runs
// once, immediately, at panel start), ResyncDaemon, RestartService,
// SaveSettings and AutoInstallL2TP — so a deployed build repairs a
// hook-less host with no admin action. Callers that cannot fail the
// operation use ensureL2TPAccountingHooksBestEffort, which logs a
// failure instead of returning it.
func (s *L2TPService) EnsureL2TPAccountingHooks() error {
	for _, dir := range []string{filepath.Dir(getL2TPIPUpHookPath()), filepath.Dir(getL2TPIPDownHookPath()), l2tpSessionsDir(), l2tpFinalDir()} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	for _, hook := range []struct {
		path    string
		content string
	}{
		{getL2TPIPUpHookPath(), renderL2TPIPUpHook()},
		{getL2TPIPDownHookPath(), renderL2TPIPDownHook()},
	} {
		if existing, err := os.ReadFile(hook.path); err == nil && string(existing) == hook.content {
			if err := os.Chmod(hook.path, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.WriteFile(hook.path, []byte(hook.content), 0755); err != nil {
			return err
		}
	}
	return nil
}

// ensureL2TPAccountingHooksBestEffort installs/repairs the accounting
// hooks without failing the caller: a host where the hooks cannot be
// written (read-only /etc, missing pppd dirs) must keep serving, with
// the failure visible in the panel log.
func (s *L2TPService) ensureL2TPAccountingHooksBestEffort() {
	if err := s.EnsureL2TPAccountingHooks(); err != nil {
		logger.Warningf("l2tp: accounting hooks not installed: %v", err)
	}
}

// certMatchesHost reports whether PEM cert's CN and SAN cover host (IP SAN for IPs, DNS SAN otherwise). Pure — unit tested.
func certMatchesHost(certPEM []byte, host string) bool {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false
	}
	if cert.Subject.CommonName != host {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		for _, cip := range cert.IPAddresses {
			if cip.Equal(ip) {
				return true
			}
		}
		return false
	}
	for _, n := range cert.DNSNames {
		if n == host {
			return true
		}
	}
	return false
}
func generateIPSecCert(certPath, keyPath, host string) error {
	san := "DNS:" + host
	if ip := net.ParseIP(host); ip != nil {
		san = "IP:" + host
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	script := fmt.Sprintf("set -e\nmkdir -p /etc/ipsec.d/certs /etc/ipsec.d/private\nopenssl req -new -x509 -days 3650 -nodes -newkey rsa:2048 -keyout %s -out %s -subj \"/CN=%s\" -addext \"subjectAltName=%s\" >/dev/null 2>&1\nchmod 600 %s\n", keyPath, certPath, host, san, keyPath)
	_, err := execModuleBash(ctx, script)
	return err
}
func ensureCertForHost(certPath, keyPath, host string) error {
	if data, err := os.ReadFile(certPath); err == nil {
		if _, err := os.Stat(keyPath); err == nil && certMatchesHost(data, host) {
			return nil
		}
	}
	return generateIPSecCert(certPath, keyPath, host)
}

// ensureIPSecCertificate generates/regenerates (on CN/SAN mismatch, D5) the default IKEv2 cert.
func (s *L2TPService) ensureIPSecCertificate() error {
	inbounds, _ := loadIPSecInbounds()
	for i := range inbounds {
		if inbounds[i].IsDefault {
			return s.ensureIKEv2InboundCert(&inbounds[i])
		}
	}
	return s.ensureIKEv2InboundCert(nil)
}

// saveL2TPModulePSK updates the legacy key and its matching inbound override
// atomically. A distinct inbound key may have been set independently: never
// overwrite it from the legacy settings form.
func saveL2TPModulePSK(psk string) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var setting model.Setting
		err := tx.Where("key = ?", "l2tp_psk").First(&setting).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		oldKey := strings.TrimSpace(setting.Value)
		if psk == oldKey {
			return nil // An unrelated settings save may re-submit the stored key.
		}

		var inbound model.VpnInbound
		err = tx.Where("kind = ?", model.VpnInboundKindL2TP).Order("is_default DESC, id ASC").First(&inbound).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil {
			settings := map[string]json.RawMessage{}
			if raw := strings.TrimSpace(inbound.Settings); raw != "" {
				if err := json.Unmarshal([]byte(raw), &settings); err != nil {
					return fmt.Errorf("decode L2TP inbound settings: %w", err)
				}
			}
			inboundKey := ParseL2tpInboundSettings(&inbound).PSK
			if inboundKey != "" && inboundKey != oldKey && inboundKey != psk {
				return errors.New("the L2TP inbound uses a separate pre-shared key; change it in the unified Inbounds editor")
			}
			if inboundKey != psk {
				if settings == nil {
					settings = map[string]json.RawMessage{}
				}
				encoded, err := json.Marshal(psk)
				if err != nil {
					return err
				}
				settings["psk"] = encoded
				updated, err := json.Marshal(settings)
				if err != nil {
					return err
				}
				if err := tx.Model(&inbound).Update("settings", string(updated)).Error; err != nil {
					return err
				}
			}
		}
		if setting.Id != 0 {
			return tx.Model(&setting).Update("value", psk).Error
		}
		return tx.Create(&model.Setting{Key: "l2tp_psk", Value: psk}).Error
	})
}

// SaveSettings persists module settings, rewrites daemon configs + secrets
// and restarts the stack when installed.
func (s *L2TPService) SaveSettings(remoteHost string, psk string, subnet string, dns1 string, dns2 string) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	if psk = strings.TrimSpace(psk); psk != "" {
		if !validL2TPSecret(psk) {
			return errors.New("PSK must not contain spaces, quotes or backslashes")
		}
		if err := saveL2TPModulePSK(psk); err != nil {
			return fmt.Errorf("save PSK: %w", err)
		}
	}
	if err := moduleSettingSet("l2tp_remote_host", strings.TrimSpace(remoteHost)); err != nil {
		return fmt.Errorf("save remote host: %w", err)
	}
	if subnet = strings.TrimSpace(subnet); subnet != "" {
		if _, _, _, err := subnetPool(subnet); err != nil {
			return err
		}
		if err := moduleSettingSet("l2tp_subnet", subnet); err != nil {
			return fmt.Errorf("save subnet: %w", err)
		}
	}
	if dns1 = strings.TrimSpace(dns1); dns1 != "" {
		if err := moduleSettingSet("l2tp_dns1", dns1); err != nil {
			return fmt.Errorf("save DNS1: %w", err)
		}
	}
	if dns2 = strings.TrimSpace(dns2); dns2 != "" {
		if err := moduleSettingSet("l2tp_dns2", dns2); err != nil {
			return fmt.Errorf("save DNS2: %w", err)
		}
	}

	if s.isInstalled() {
		if err := s.writeDaemonConfigs(); err != nil {
			return err
		}
		s.ensureL2TPAccountingHooksBestEffort()
		if err := s.SyncSecrets(); err != nil {
			return err
		}
		ensureIPSecFirewall(s.effectiveSubnet(), ikev2NATSubnets(loadL2TPSettings().Subnet))
		if err := s.restartDaemons(); err != nil {
			return err
		}
	}
	return nil
}

// RestartService rewrites configs and restarts strongSwan + xl2tpd.
func (s *L2TPService) RestartService() error {
	s.lock.Lock()
	defer s.lock.Unlock()

	if err := s.writeDaemonConfigs(); err != nil {
		return err
	}
	s.ensureL2TPAccountingHooksBestEffort()
	if err := s.SyncSecrets(); err != nil {
		return err
	}
	ensureIPSecFirewall(s.effectiveSubnet(), ikev2NATSubnets(loadL2TPSettings().Subnet))
	return s.restartDaemons()
}

// AutoInstallL2TP installs strongSwan + xl2tpd + ppp, writes all configs and
// hooks, generates the PSK (when unset) and the IKEv2 certificate, sets up
// NAT and starts the stack.
func (s *L2TPService) AutoInstallL2TP() error {
	s.lock.Lock()
	defer s.lock.Unlock()

	if loadL2TPSettings().PSK == "" {
		if err := moduleSettingSet("l2tp_psk", RandomOpenVPNSubId()+RandomOpenVPNSubId()); err != nil {
			return fmt.Errorf("failed to generate and persist the L2TP PSK: %w", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	script := `
export DEBIAN_FRONTEND=noninteractive
if ! command -v ipsec >/dev/null 2>&1 || ! command -v xl2tpd >/dev/null 2>&1 || ! command -v pppd >/dev/null 2>&1; then
    if command -v apt-get >/dev/null 2>&1; then
        apt-get update -y || true
        apt-get install -y strongswan xl2tpd ppp openssl iptables || true
    elif command -v dnf >/dev/null 2>&1; then
        dnf install -y strongswan xl2tpd ppp openssl iptables || true
    elif command -v yum >/dev/null 2>&1; then
        yum install -y strongswan xl2tpd ppp openssl iptables || true
    elif command -v pacman >/dev/null 2>&1; then
        pacman -Sy --noconfirm strongswan xl2tpd ppp openssl iptables || true
    fi
fi
mkdir -p /etc/xl2tpd /etc/ppp /etc/ipsec.d/certs /etc/ipsec.d/private
sysctl -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || true
`
	if _, err := execModuleBash(ctx, script); err != nil {
		return fmt.Errorf("auto-install failed: %w", err)
	}
	if err := s.ensureIPSecCertificate(); err != nil {
		return fmt.Errorf("failed to prepare IKEv2 certificate: %w", err)
	}
	if err := s.writeDaemonConfigs(); err != nil {
		return err
	}
	if err := s.EnsureL2TPAccountingHooks(); err != nil {
		return err
	}
	if err := s.SyncSecrets(); err != nil {
		return err
	}
	ensureIPSecFirewall(s.effectiveSubnet(), ikev2NATSubnets(loadL2TPSettings().Subnet))

	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel2()
	for _, unit := range []string{"strongswan-starter", "xl2tpd"} {
		_, _ = execModulePrivileged(ctx2, "systemctl", "enable", unit)
	}
	if err := s.restartDaemons(); err != nil {
		return err
	}
	return nil
}

// GetLog returns recent strongSwan / xl2tpd journal records.
func (s *L2TPService) GetLog() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := execModuleBash(ctx, "journalctl -u xl2tpd -u strongswan-starter -u strongswan -u ipsec -n 100 --no-pager 2>/dev/null")
	if err != nil {
		return "", err
	}
	return string(out), nil
}
