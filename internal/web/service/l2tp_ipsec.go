package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/bits"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
)

// Multi-inbound IPsec support for the L2TP module (Ovira study §2.4/§2.5):
// strongSwan stays ONE shared stack per host, but IKEv2 becomes a
// first-class multi-inbound protocol — every enabled IKEv2 VpnInbound gets
// its own conn section, its own server certificate and its own delivery
// artifacts — while L2TP stays a single inbound whose Settings carry the
// per-inbound PSK (falling back to the legacy module-level l2tp_psk).

// L2tpInboundSettings is the parsed Settings JSON of the l2tp-kind inbound.
type L2tpInboundSettings struct {
	PSK  string `json:"psk"`
	DNS1 string `json:"dns1"`
	DNS2 string `json:"dns2"`
}

// ParseL2tpInboundSettings decodes an inbound's Settings JSON; malformed or
// empty settings yield zero values (callers apply their fallbacks).
func ParseL2tpInboundSettings(ib *model.VpnInbound) L2tpInboundSettings {
	var st L2tpInboundSettings
	if ib == nil || strings.TrimSpace(ib.Settings) == "" {
		return st
	}
	_ = json.Unmarshal([]byte(ib.Settings), &st)
	st.PSK = strings.TrimSpace(st.PSK)
	st.DNS1 = strings.TrimSpace(st.DNS1)
	st.DNS2 = strings.TrimSpace(st.DNS2)
	return st
}

// effectiveL2TPPSK resolves the L2TP PSK: the l2tp inbound's own PSK wins,
// the module setting l2tp_psk is the fallback (foundation migration seeded
// the inbound from the live module PSK, so the two agree until edited).
func effectiveL2TPPSK(l2tpInbound *model.VpnInbound) string {
	if psk := ParseL2tpInboundSettings(l2tpInbound).PSK; psk != "" {
		return psk
	}
	return loadL2TPSettings().PSK
}

// loadIPSecInbounds reads the registry for the IPsec kinds. A registry that
// is empty or unreadable yields nil slices, and callers fall back to the
// legacy single-inbound behaviour.
func loadIPSecInbounds() (ikev2 []model.VpnInbound, l2tp *model.VpnInbound) {
	svc := NewVpnInboundService()
	all, err := svc.ListInbounds("")
	if err != nil {
		return nil, nil
	}
	for i := range all {
		switch all[i].Kind {
		case model.VpnInboundKindIKEv2:
			if all[i].Enable {
				ikev2 = append(ikev2, all[i])
			}
		case model.VpnInboundKindL2TP:
			if l2tp == nil {
				cp := all[i]
				l2tp = &cp
			}
		}
	}
	return ikev2, l2tp
}

// ikev2ConnName is the strongSwan conn name for an IKEv2 inbound. The
// default inbound keeps the historic "IKEv2-EAP" name so existing configs,
// logs and tooling keep matching; named inbounds get "IKEv2-<Name>".
func ikev2ConnName(ib *model.VpnInbound) string {
	if ib == nil || ib.IsDefault {
		return "IKEv2-EAP"
	}
	return "IKEv2-" + ib.Name
}

// ikev2ConfiguredHost is the identity paired with the responder certificate.
// A default inbound can override the module host while retaining the legacy certificate path.
func ikev2ConfiguredHost(ib *model.VpnInbound, moduleHost string) string {
	if ib != nil {
		if host := strings.TrimSpace(ib.RemoteHost); host != "" {
			return host
		}
	}
	return strings.TrimSpace(moduleHost)
}

// ikev2CertPath / ikev2KeyPath locate an inbound's server certificate. The
// default inbound keeps the historic nova-server paths.
func ikev2CertPath(ib *model.VpnInbound) string {
	if ib == nil || ib.IsDefault {
		return l2tpServerCertPath
	}
	return filepath.Join("/etc/ipsec.d/certs", ib.Name+".pem")
}

func ikev2KeyPath(ib *model.VpnInbound) string {
	if ib == nil || ib.IsDefault {
		return l2tpServerKeyPath
	}
	return filepath.Join("/etc/ipsec.d/private", ib.Name+"-key.pem")
}

// RenderIPSecConfMulti renders /etc/ipsec.conf for many IKEv2 inbounds plus
// the single L2TP conn: one "IKEv2-…" conn per inbound (own cert + leftid),
// exactly one L2TP-IPSec conn as before. Pure function — unit tested.
// defaultIKEv2Pool is the VIP pool IKEv2 hands out when no inbound sets
// its own Subnet. It MUST differ from the L2TP PPP pool: both used to
// fall back to the module l2tp_subnet, so an IKEv2 VIP and a PPP peer
// address could collide in the same /24 and IKEv2 establishment stalled
// live L2TP traffic (finding B). L2TP keeps the module subnet; IKEv2
// gets its own /24.
const defaultIKEv2Pool = "10.13.0.0/24"

// ikev2PoolFallbacks are tried in order when the inbound's own Subnet is
// unset, invalid or overlapping the L2TP pool.
var ikev2PoolFallbacks = []string{defaultIKEv2Pool, "10.14.0.0/24", "10.15.0.0/24", "10.16.0.0/24"}

// cidrsOverlap reports whether two CIDRs share any address. Pure — unit
// tested.
func cidrsOverlap(a, b string) bool {
	_, na, errA := net.ParseCIDR(strings.TrimSpace(a))
	_, nb, errB := net.ParseCIDR(strings.TrimSpace(b))
	if errA != nil || errB != nil {
		return false
	}
	return na.Contains(nb.IP) || nb.Contains(na.IP)
}

// resolveIKEv2Pool picks the VIP pool for one IKEv2 inbound: the
// inbound's own Subnet when set, valid and non-overlapping with the L2TP
// pool, otherwise the first fallback that does not overlap it. The
// module l2tp_subnet is deliberately NOT a candidate — it IS the L2TP
// pool, so falling back to it was the finding-B collision. Pure except
// for the overlap warning log — unit tested.
func resolveIKEv2Pool(ib *model.VpnInbound, l2tpPool string) string {
	if ib != nil {
		if want := strings.TrimSpace(ib.Subnet); want != "" {
			if _, _, err := net.ParseCIDR(want); err != nil {
				logger.Warningf("l2tp: IKEv2 inbound %q has invalid subnet %q, using default pool", ib.Name, want)
			} else if !cidrsOverlap(want, l2tpPool) {
				return want
			} else {
				logger.Warningf("l2tp: IKEv2 inbound %q subnet %q overlaps the L2TP pool %q, using a separate pool", ib.Name, want, l2tpPool)
			}
		}
	}
	for _, cand := range ikev2PoolFallbacks {
		if !cidrsOverlap(cand, l2tpPool) {
			return cand
		}
	}
	return defaultIKEv2Pool
}
func ikev2NATSubnets(moduleSubnet string) []string {
	ikev2, l2tpIb := loadIPSecInbounds()
	l2tpPool := effectiveL2TPSubnet(l2tpIb, moduleSubnet)
	seen := map[string]bool{}
	var out []string
	for i := range ikev2 {
		pool := resolveIKEv2Pool(&ikev2[i], l2tpPool)
		if !seen[pool] {
			seen[pool] = true
			out = append(out, pool)
		}
	}
	return out
}
func RenderIPSecConfMulti(ikev2Inbounds []model.VpnInbound, l2tpInbound *model.VpnInbound, serverHost string) string {
	return RenderIPSecConfMultiWithPool(ikev2Inbounds, l2tpInbound, serverHost, defaultL2TPSubnet)
}
func RenderIPSecConfMultiWithPool(ikev2Inbounds []model.VpnInbound, l2tpInbound *model.VpnInbound, serverHost string, moduleSubnet string) string {
	return renderIPSecConfMulti(ikev2Inbounds, l2tpInbound, serverHost, moduleSubnet, false)
}

// renderIPSecConfMulti renders /etc/ipsec.conf for many IKEv2 inbounds
// plus the single L2TP conn. The L2TP conn follows its inbound's enable
// flag (defect 3b): a disabled L2TP inbound renders no conn, so new
// dials fail at the IPsec stage. legacyL2TP is true only for the legacy
// no-registry wrapper (RenderIPSecConf), where the conn is always
// rendered as before; in the multi path a missing L2TP inbound (nil)
// also renders no conn — there is no inbound to serve it.
func renderIPSecConfMulti(ikev2Inbounds []model.VpnInbound, l2tpInbound *model.VpnInbound, serverHost string, moduleSubnet string, legacyL2TP bool) string {
	dns1, dns2 := defaultL2TPDNS, defaultL2TPDNS2
	if l2tpInbound != nil {
		if st := ParseL2tpInboundSettings(l2tpInbound); st.DNS1 != "" {
			dns1 = st.DNS1
			if st.DNS2 != "" {
				dns2 = st.DNS2
			}
		}
	}
	dns := dns1
	if dns2 != "" {
		dns = dns1 + "," + dns2
	}
	// The L2TP PPP pool and the IKEv2 VIP pools must not overlap
	// (finding B); resolve every IKEv2 pool against it.
	l2tpPool := effectiveL2TPSubnet(l2tpInbound, moduleSubnet)

	var b strings.Builder
	b.WriteString(`# Managed by NOVA X Panel — do not edit by hand.
config setup
    charondebug="ike 1, knl 1, cfg 0"
    uniqueids=no

`)
	if legacyL2TP || (l2tpInbound != nil && l2tpInbound.Enable) {
		b.WriteString(`conn L2TP-IPSec
    keyexchange=ikev1
    authby=secret
    type=transport
    left=%any
    leftprotoport=17/1701
    right=%any
    rightprotoport=17/%any
    ike=aes256-sha256-modp2048,aes128-sha256-modp2048!
    esp=aes256-sha256,aes128-sha256!
    dpddelay=30
    dpdaction=clear
    auto=add
`)
		// Pin the responder identity to the public entry host, like
		// the IKEv2 conns: strict clients dial that host and reject
		// an ID naming the GRE/tunnel address the packets actually
		// arrive on (10.10.1.1). The L2TP inbound's own RemoteHost
		// wins over the module remote host: the module host is the
		// server's own IP, which no client dials.
		l2tpLeftID := strings.TrimSpace(serverHost)
		if l2tpInbound != nil && strings.TrimSpace(l2tpInbound.RemoteHost) != "" {
			l2tpLeftID = strings.TrimSpace(l2tpInbound.RemoteHost)
		}
		if l2tpLeftID != "" {
			fmt.Fprintf(&b, "    leftid=%s\n", l2tpLeftID)
		}
	}
	for i := range ikev2Inbounds {
		ib := &ikev2Inbounds[i]
		leftID := ikev2ConfiguredHost(ib, serverHost)
		fmt.Fprintf(&b, `
conn %s
    keyexchange=ikev2
    left=%%any
    leftauth=pubkey
    leftcert=%s
    leftid=%s
    leftsendcert=always
    leftsubnet=%s
    right=%%any
    rightauth=eap-mschapv2
    rightsendcert=never
    rightdns=%s
    rightsourceip=%s
    dpddelay=30
    dpdaction=clear
    auto=add
`, ikev2ConnName(ib), ikev2CertPath(ib), leftID, ikev2ChildSubnets(leftID), dns, resolveIKEv2Pool(ib, l2tpPool))
	}
	return b.String()
}

// ikev2ChildSubnets returns the CHILD traffic selectors for one IKEv2
// inbound. The entry host itself is excluded from the tunnel: when a
// client brings up a full-tunnel CHILD, its charon installs a default
// route in table 220 with the assigned VIP as source, so the client's
// own L2TP (and OpenVPN/OpenConnect) control traffic to the entry host
// is sourced from the VIP and captured by the tunnel policy instead of
// its own transport — the L2TP packets are then decrypted at the
// server, forwarded on toward the entry host, and dropped, starving
// the PPP to death (D4, reproduced live). Excluding the entry IP keeps
// a direct route to it, so the other protocols keep their own
// transport while everything else still goes through the tunnel.
// The exclusion is an explicit minimal CIDR list, not address ranges:
// charon installs one route per traffic selector, and a range installs
// as its covering supernet, which would silently re-include the
// excluded address. A hostname entry cannot be excluded, so it keeps
// the historic 0.0.0.0/0.
func ikev2ChildSubnets(host string) string {
	ip, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil || !ip.Is4() {
		return "0.0.0.0/0"
	}
	return strings.Join(excludeIPv4(ip), ",")
}

// excludeIPv4 returns the minimal CIDR list covering every IPv4
// address except ip, in ascending order.
func excludeIPv4(ip netip.Addr) []string {
	v := binary.BigEndian.Uint32(ip.AsSlice())
	out := []string{}
	if v > 0 {
		out = append(out, cidrCover(0, v-1)...)
	}
	if v < 0xFFFFFFFF {
		out = append(out, cidrCover(v+1, 0xFFFFFFFF)...)
	}
	return out
}

// cidrCover decomposes the inclusive range [lo, hi] into the minimal
// list of CIDR prefixes, in ascending order.
func cidrCover(lo, hi uint32) []string {
	var out []string
	cur := uint64(lo) // uint64: the last block may advance past 2^32
	end := uint64(hi)
	for cur <= end {
		lo32 := uint32(cur)
		tz := bits.TrailingZeros32(lo32)
		if lo32 == 0 {
			tz = 32
		}
		prefixLen := 32 - tz
		for {
			if block := uint64(1) << (32 - prefixLen); cur+block-1 <= end {
				break
			}
			prefixLen++
		}
		out = append(out, fmt.Sprintf("%d.%d.%d.%d/%d", byte(lo32>>24), byte(lo32>>16), byte(lo32>>8), byte(lo32), prefixLen))
		if prefixLen == 0 {
			break // /0 covers the whole range; advancing would wrap
		}
		cur += uint64(1) << (32 - prefixLen)
	}
	return out
}

// RenderIPSecSecretsMulti renders /etc/ipsec.secrets with an explicit
// (per-inbound) PSK line plus one EAP line per user — the same shape as
// RenderIPSecSecrets, but the PSK comes from the caller instead of the
// module settings. Pure function — unit tested.
func RenderIPSecSecretsMulti(psk string, users []model.L2TPUser) string {
	creds := make([]l2tpCred, 0, len(users))
	for _, u := range users {
		creds = append(creds, l2tpCred{Name: u.Name, Password: u.Password})
	}
	return RenderIPSecSecrets(psk, creds)
}
func RenderIPSecSecretsMultiForInbounds(psk string, users []model.L2TPUser, inbounds []model.VpnInbound) string {
	creds := make([]l2tpCred, 0, len(users))
	for _, u := range users {
		creds = append(creds, l2tpCred{Name: u.Name, Password: u.Password})
	}
	if len(inbounds) == 0 {
		return RenderIPSecSecrets(psk, creds)
	}
	return RenderIPSecSecretsWithKeys(psk, creds, ipsecSecretsKeyPaths(inbounds))
}

// ensureIKEv2InboundCert makes sure an IKEv2 inbound's server certificate
// exists. The default inbound uses the historic paths, but, like named
// inbounds, its certificate must identify the same host as its leftid.
func (s *L2TPService) ensureIKEv2InboundCert(ib *model.VpnInbound) error {
	host := ikev2ConfiguredHost(ib, loadL2TPSettings().remoteHost())
	return ensureCertForHost(ikev2CertPath(ib), ikev2KeyPath(ib), host)
}

// GetIKEv2CertDER returns the DER bytes of an inbound's server certificate.
// The certs are self-signed, so the server cert doubles as its own root of
// trust for client profiles (mobileconfig / strongSwan / PowerShell).
func (s *L2TPService) GetIKEv2CertDER(ib *model.VpnInbound) ([]byte, error) {
	data, err := os.ReadFile(ikev2CertPath(ib))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM block in IKEv2 server certificate")
	}
	return block.Bytes, nil
}

// --- delivery artifacts (pure generators) ---------------------------------

func randomUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return deterministicUUID(fmt.Sprintf("rand-fallback-%d", time.Now().UnixNano()))
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// GenerateIKEv2MobileConfig renders an Apple .mobileconfig for IKEv2
// EAP-MSCHAPv2: an optional Certificate payload carrying the (self-signed)
// server cert as its own root, plus the VPN payload with credentials. The
// IKE/Child SA parameters mirror the rendered conn proposal
// (aes256-sha256-modp2048 → AES-256 / SHA2-256 / DH group 14). Unsigned,
// like the L2TP profile. Pure function — unit tested.
func GenerateIKEv2MobileConfig(server, remoteId, username, password string, caCertDER []byte) string {
	vpnUUID := randomUUID()
	profileUUID := randomUUID()

	var certPayload string
	if len(caCertDER) > 0 {
		certUUID := randomUUID()
		certPayload = fmt.Sprintf(`		<dict>
			<key>PayloadType</key>
			<string>com.apple.security.root</string>
			<key>PayloadVersion</key>
			<integer>1</integer>
			<key>PayloadIdentifier</key>
			<string>com.novapanel.ikev2.cert.%s</string>
			<key>PayloadUUID</key>
			<string>%s</string>
			<key>PayloadDisplayName</key>
			<string>%s</string>
			<key>PayloadContent</key>
			<data>%s</data>
		</dict>
`, certUUID, certUUID, xmlEscape(server), base64.StdEncoding.EncodeToString(caCertDER))
	}

	saParams := `			<dict>
				<key>EncryptionAlgorithm</key>
				<string>AES-256</string>
				<key>IntegrityAlgorithm</key>
				<string>SHA2-256</string>
				<key>DiffieHellmanGroup</key>
				<integer>14</integer>
				<key>LifeTimeInMinutes</key>
				<integer>1440</integer>
			</dict>`

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>PayloadContent</key>
	<array>
%s		<dict>
			<key>PayloadType</key>
			<string>com.apple.vpn.managed</string>
			<key>PayloadVersion</key>
			<integer>1</integer>
			<key>PayloadIdentifier</key>
			<string>com.novapanel.ikev2.%s</string>
			<key>PayloadUUID</key>
			<string>%s</string>
			<key>UserDefinedName</key>
			<string>NOVA IKEv2</string>
			<key>VPNType</key>
			<string>IKEv2</string>
			<key>IKEv2</key>
			<dict>
				<key>RemoteAddress</key>
				<string>%s</string>
				<key>RemoteIdentifier</key>
				<string>%s</string>
				<key>LocalIdentifier</key>
				<string>%s</string>
				<key>AuthenticationMethod</key>
				<string>None</string>
				<key>ExtendedAuthEnabled</key>
				<integer>1</integer>
				<key>AuthName</key>
				<string>%s</string>
				<key>AuthPassword</key>
				<string>%s</string>
				<key>DeadPeerDetectionRate</key>
				<string>Medium</string>
				<key>DisableMOBIKE</key>
				<integer>0</integer>
				<key>IKESecurityAssociationParameters</key>
%s
				<key>ChildSecurityAssociationParameters</key>
%s
			</dict>
		</dict>
	</array>
	<key>PayloadDisplayName</key>
	<string>NOVA IKEv2</string>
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
`, certPayload, vpnUUID, vpnUUID,
		xmlEscape(server), xmlEscape(remoteId), xmlEscape(username),
		xmlEscape(username), xmlEscape(password),
		saParams, saParams, profileUUID, profileUUID)
}

// GenerateSSwanProfile renders a strongSwan Android JSON profile
// (ikev2-eap) with the server cert embedded when available. Pure function —
// unit tested; the output is always valid JSON.
func GenerateSSwanProfile(profileName, server, username, password string, caCertDER []byte) string {
	remote := map[string]any{"addr": server}
	if len(caCertDER) > 0 {
		remote["cert"] = base64.StdEncoding.EncodeToString(caCertDER)
	}
	profile := map[string]any{
		"uuid":   randomUUID(),
		"name":   profileName,
		"type":   "ikev2-eap",
		"remote": remote,
		"local": map[string]any{
			"eap": map[string]any{"user": username, "password": password},
		},
	}
	data, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(data)
}

// GenerateIKEv2PowerShell renders the Windows setup script for IKEv2: it
// trusts the server cert (machine Root store) and creates an EAP-MSCHAPv2
// VpnConnection whose IPsec parameters match the conn proposal
// (aes256-sha256-modp2048 → AES-256 / SHA-256 / DH group 14). Pure function
// — unit tested.
func GenerateIKEv2PowerShell(connectionName, server string, caCertBase64 string) string {
	return fmt.Sprintf(`# NOVA X Panel — IKEv2 setup for Windows. Run in an elevated PowerShell.
# Creates the "%s" connection to %s (IKEv2, EAP-MSCHAPv2).

# 1. Trust the server certificate (self-signed, acts as its own root).
$certPath = Join-Path $env:TEMP "nova-ikev2-ca.cer"
[IO.File]::WriteAllBytes($certPath, [Convert]::FromBase64String("%s"))
Import-Certificate -FilePath $certPath -CertStoreLocation Cert:\LocalMachine\Root | Out-Null
Remove-Item $certPath -Force

# 2. EAP configuration: EAP-MSCHAPv2 (type 26) inside EapHost.
$eapXml = @'
<EapHostConfig xmlns="http://www.microsoft.com/provisioning/EapHostConfig"><EapMethod><Type xmlns="http://www.microsoft.com/provisioning/EapCommon">26</Type><VendorId xmlns="http://www.microsoft.com/provisioning/EapCommon">0</VendorId><VendorType xmlns="http://www.microsoft.com/provisioning/EapCommon">0</VendorType><AuthorId xmlns="http://www.microsoft.com/provisioning/EapCommon">0</AuthorId></EapMethod><Config xmlns="http://www.microsoft.com/provisioning/EapHostConfig"><Eap xmlns="http://www.microsoft.com/provisioning/BaseEapConnectionPropertiesV1"><Type>26</Type><EapType xmlns="http://www.microsoft.com/provisioning/MsChapV2ConnectionPropertiesV1"><UseWinLogonCredentials>false</UseWinLogonCredentials></EapType></Eap></Config></EapHostConfig>
'@
$eapConfig = New-EapConfiguration -EapConfigXmlStream ([xml]$eapXml)

# 3. Create the connection (credentials are remembered after first sign-in).
Add-VpnConnection -Name "%s" -ServerAddress "%s" -TunnelType Ikev2 -AuthenticationMethod Eap -EapConfigXmlStream $eapConfig.EapConfigXmlStream -EncryptionLevel Maximum -RememberCredential -Force

# 4. Pin the IPsec proposal to match the server (AES-256 / SHA-256 / DH14).
Set-VpnConnectionIPsecConfiguration -ConnectionName "%s" -AuthenticationTransformConstants GCMAES256 -CipherTransformConstants GCMAES256 -DHGroup Group14 -IntegrityCheckMethod SHA256 -PfsGroup None -EncryptionMethod GCMAES256 -Force

Write-Host "Done. Connect '%s' from Settings > VPN and sign in with your panel username/password."
`, connectionName, server, caCertBase64, connectionName, server, connectionName, connectionName)
}

// GenerateL2TPPowerShell renders the Windows setup script for L2TP/IPsec:
// an MsChapV2 VpnConnection with the per-inbound PSK, plus the NAT-T
// registry value Windows needs behind NAT. Pure function — unit tested.
func GenerateL2TPPowerShell(connectionName, server, psk string) string {
	return fmt.Sprintf(`# NOVA X Panel — L2TP/IPsec setup for Windows. Run in an elevated PowerShell.
# Creates the "%s" connection to %s (L2TP over IPsec, MS-CHAPv2).

Add-VpnConnection -Name "%s" -ServerAddress "%s" -TunnelType L2tp -L2tpPsk '%s' -AuthenticationMethod MsChapV2 -EncryptionLevel Required -RememberCredential -Force

# Allow L2TP/IPsec behind NAT (server and/or client behind a NAT device).
Set-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Services\PolicyAgent" -Name "AssumeUDPEncapsulationContextOnSendRule" -Value 2 -Type DWord -Force

# The registry value takes effect after the PolicyAgent and RasMan services
# restart — or simply reboot Windows — before connecting.
# Restart-Service PolicyAgent, RasMan -Force

Write-Host "Done. Reboot (or restart PolicyAgent/RasMan), then connect '%s' and sign in with your panel username/password."
`, connectionName, server, connectionName, server, psk, connectionName)
}

// --- IKEv2 session metering via `ipsec statusall` --------------------------

// IPSecLiveSession is one established IKE SA from `ipsec statusall`, with
// its CHILD_SA byte counters summed.
type IPSecLiveSession struct {
	ConnName     string
	UniqueId     string
	Identity     string
	hasRx, hasTx bool
	BytesIn      int64 // bytes_i: client -> server (user upload)
	BytesOut     int64 // bytes_o: server -> client (user download)
	children     map[string]ikev2ChildSample
}

var (
	ipsecSAHeaderRe = regexp.MustCompile(`^([A-Za-z0-9_.-]+)\[(\d+)\]:`)
	// The remote endpoint of an ESTABLISHED SA header:
	// "local[local-id]...remote[remote-id]". For EAP conns the remote-id
	// IS the user's EAP identity — real strongSwan statusall output has
	// no separate identity line (verified live, strongSwan 5.9.13).
	ipsecSAHeaderRemoteRe = regexp.MustCompile(`\.\.\.\S+?\[([^\]]+)\]`)
	// Conn-definition lines in the "Connections:" section ("IKEv2-EAP:"
	// and its repeated-name sub-lines). SA/CHILD lines never match: a
	// "[n]:"/"{n}:" suffix intervenes before the colon.
	ipsecConnDefRe  = regexp.MustCompile(`^([A-Za-z0-9_.-]+):(\s|$)`)
	ipsecEAPIdentRe = regexp.MustCompile(`Remote EAP identity:\s*(\S+)`)
	ipsecBytesInRe  = regexp.MustCompile(`(\d+)\s+bytes_i|bytes_i\s*\(\s*(\d+)`)
	ipsecBytesOutRe = regexp.MustCompile(`(\d+)\s+bytes_o|bytes_o\s*\(\s*(\d+)`)
	ipsecChildRe    = regexp.MustCompile(`^[A-Za-z0-9_.-]+\{(\d+)\}:`)
	ipsecChildSPIs  = regexp.MustCompile(`SPIs: ([0-9a-fA-F]+)_i ([0-9a-fA-F]+)_o`)
)

func ipsecByteCount(re *regexp.Regexp, line string) (int64, bool) {
	m := re.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	for _, g := range m[1:] {
		if g != "" {
			n, err := strconv.ParseInt(g, 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

// ParseIPSecStatusAll parses `ipsec statusall` output into live IKE SAs.
// Tolerant, regex-based: IKE SA header lines ("IKEv2-EAP[6]: ESTABLISHED
// …") open a session and name its user — for EAP conns the identity is
// the bracketed remote ID in the header itself ("…10.10.1.2[alice]"),
// which is the ONLY place real strongSwan statusall prints it (there is
// no "Remote EAP identity:" line in statusall; that line is still
// honoured when present). The CHILD_SA counter lines ("… N bytes_i …,
// M bytes_o …") fill the counters. SAs whose identity cannot be
// attributed to a user are returned with an empty Identity. Pure
// function — unit tested.
//
// Header identities are harvested only for conns the "Connections:"
// section marks as EAP ("remote: uses EAP… authentication") — a cert or
// PSK conn's remote ID is not a panel username, and mistaking it for one
// would make the sync tear down healthy non-EAP SAs as "ineligible".
// When the output carries no Connections section at all, identities are
// harvested for every conn (truncated-output fallback). IP-shaped and
// DN-shaped ("C=…, CN=…") remote IDs are never treated as identities.
func ParseIPSecStatusAll(output string) []IPSecLiveSession {
	return parseIPSecSessions(output, pendingIPSecSAs(output))
}

// A negotiating SA has no CHILD counters yet. Its detail lines repeat
// the same [id] prefix, so exclude the entire SA, not just its header.
var ipsecConnectingHeader = regexp.MustCompile(`(?m)^[ \t]*([A-Za-z0-9_.-]+)\[(\d+)\]:[ \t]*CONNECTING(?:,|[ \t]|$)`)

func pendingIPSecSAs(output string) map[string]bool {
	pending := make(map[string]bool)
	for _, m := range ipsecConnectingHeader.FindAllStringSubmatch(output, -1) {
		pending[m[1]+"|"+m[2]] = true
	}
	return pending
}

func parseIPSecSessions(output string, pending map[string]bool) []IPSecLiveSession {
	var sessions []IPSecLiveSession
	idx := map[string]int{} // conn|unique -> position in sessions
	var cur *IPSecLiveSession
	eapConns := map[string]bool{}
	curConnDef := ""
	sawConnDef := false
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if m := ipsecConnDefRe.FindStringSubmatch(trimmed); m != nil {
			curConnDef = m[1]
			sawConnDef = true
			if strings.Contains(trimmed, "remote:") && strings.Contains(trimmed, "uses EAP") {
				eapConns[curConnDef] = true
			}
		}
		if m := ipsecSAHeaderRe.FindStringSubmatch(trimmed); m != nil {
			key := m[1] + "|" + m[2]
			if pending[key] {
				cur = nil
				continue
			}
			if pos, ok := idx[key]; ok {
				cur = &sessions[pos]
			} else {
				sessions = append(sessions, IPSecLiveSession{ConnName: m[1], UniqueId: m[2]})
				idx[key] = len(sessions) - 1
				cur = &sessions[len(sessions)-1]
			}
			if cur.Identity == "" && (!sawConnDef || eapConns[cur.ConnName]) {
				if rm := ipsecSAHeaderRemoteRe.FindStringSubmatch(trimmed); rm != nil {
					if id := strings.TrimSpace(rm[1]); id != "" && net.ParseIP(id) == nil && !strings.Contains(id, "=") {
						cur.Identity = id
					}
				}
			}
		}
		if cur == nil {
			continue
		}
		if m := ipsecEAPIdentRe.FindStringSubmatch(line); m != nil {
			cur.Identity = m[1]
		}
		rx, gotRx := ipsecByteCount(ipsecBytesInRe, line)
		tx, gotTx := ipsecByteCount(ipsecBytesOutRe, line)
		if gotRx {
			cur.hasRx = true
			cur.BytesIn += rx
		}
		if gotTx {
			cur.hasTx = true
			cur.BytesOut += tx
		}
		if id := ipsecChildRe.FindStringSubmatch(trimmed); id != nil {
			if cur.children == nil {
				cur.children = make(map[string]ikev2ChildSample)
			}
			child := cur.children[id[1]]
			if spis := ipsecChildSPIs.FindStringSubmatch(trimmed); spis != nil {
				child.Key = ikev2ChildKey(id[1], spis[1], spis[2])
			}
			if gotRx && gotTx {
				child.Rx, child.Tx, child.Complete = rx, tx, true
			}
			cur.children[id[1]] = child
		}
	}
	return sessions
}

// syncIKEv2Sessions folds `ipsec statusall` counters into L2TPUser totals.
//
// Per-child counters share a high-water mark with queued VICI final events.
// If VICI is unavailable or loses an event, statusall alone can still miss
// the final bytes of a session or an entire between-poll connection.
func (s *L2TPService) syncIKEv2Sessions(db *gorm.DB) {
	// 15s, not 5s: the privileged-exec systemd-run probe alone budgets
	// 8s (systemdRunProbeTimeout), so a 5s caller context lets a slow
	// probe starve the direct-exec fallback entirely.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := execModulePrivileged(ctx, "ipsec", "statusall")
	if err != nil {
		// strongSwan not running/installed: nothing to fold, and no
		// basis for dropping rows (the failure proves nothing about SAs).
		// Logged, not swallowed: a silent return here is indistinguishable
		// from "no live SAs" and hid a total IKEv2 accounting outage.
		logger.Warningf("l2tp: ipsec statusall failed, IKEv2 traffic not folded: %v", err)
		return
	}
	sessions := ParseIPSecStatusAll(string(out))
	if !completeIPSecSnapshot(string(out), sessions) {
		logger.Warningf("l2tp: incomplete statusall, retaining previous session baselines")
		return
	}
	nowMs := time.Now().UnixMilli()
	nowSec := time.Now().Unix()

	eligible := map[string]bool{}
	for _, c := range eligibleL2TPUsers(db, nowMs) {
		eligible[strings.ToLower(c.Name)] = true
	}
	// Backstop for the ResyncDaemon teardown: an SA of a conn the
	// registry no longer wants (inbound disabled/deleted) is torn down
	// here too, even when its user is still eligible — a disabled
	// inbound must stop serving within one job cycle even if its
	// resync-time teardown failed transiently.
	ikev2Inbounds, l2tpInbound := loadIPSecInbounds()
	wantConns := configuredIPSecConnNames(ikev2Inbounds, l2tpInbound, hasIPSecRegistry())

	liveKeys := map[[3]string]bool{}
	for _, sess := range sessions {
		if !wantConns[sess.ConnName] {
			downCtx, downCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = execModulePrivileged(downCtx, "ipsec", "down", sess.ConnName+"["+sess.UniqueId+"]")
			downCancel()
			continue
		}
		if sess.Identity == "" {
			continue // cannot attribute bytes without an EAP identity
		}
		iface := "ikev2:" + sess.ConnName
		liveKeys[ikev2SessionKey(iface, sess.Identity, sess.UniqueId)] = true

		if !eligible[strings.ToLower(sess.Identity)] {
			// Blocked / disabled / expired / over quota: tear the SA down
			// (best effort; the secrets re-render already bars re-login).
			downCtx, downCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = execModulePrivileged(downCtx, "ipsec", "down", sess.ConnName+"["+sess.UniqueId+"]")
			downCancel()
			continue
		}

		if err := foldIKEv2Traffic(db, iface, sess, nowSec, nowMs); err != nil {
			logger.Errorf("l2tp: folding IKEv2 counters for %s failed: %v", sess.Identity, err)
		}
	}

	// Mark vanished SAs offline. Their VICI event can settle bytes even
	// after this sweep, since child high-water marks stay durable.
	var rows []model.L2TPSession
	if err := db.Where("ended = ? AND interface LIKE ?", false, "ikev2:%").Find(&rows).Error; err != nil {
		logger.Errorf("l2tp: listing IKEv2 session rows for sweep failed: %v", err)
	}
	for i := range rows {
		key := ikev2SessionKey(rows[i].Interface, rows[i].Name, rows[i].RemoteIp)
		if !liveKeys[key] {
			if err := db.Model(&rows[i]).Updates(map[string]any{"ended": true, "ended_at": nowMs}).Error; err != nil {
				logger.Errorf("l2tp: ending stale IKEv2 session row for %s failed: %v", rows[i].Name, err)
			}
		}
	}
}

func ikev2SessionKey(iface, name, saID string) [3]string {
	return [3]string{iface, strings.ToLower(name), saID}
}

// foldIKEv2Traffic records a baseline per SA. Multiple SAs for the same
// client and inbound can coexist during reconnect/rekey; they must never
// replace each other's baseline. Commit the baseline and the delta together.
func foldIKEv2Traffic(db *gorm.DB, iface string, sess IPSecLiveSession, nowSec, nowMs int64) error {
	return db.Transaction(func(tx *gorm.DB) error {
		name := strings.ToLower(sess.Identity)
		var row model.L2TPSession
		err := tx.Where("LOWER(name) = ? AND interface = ? AND remote_ip = ? AND ended = ?", name, iface, sess.UniqueId, false).
			Order("connected_at DESC, id DESC").First(&row).Error
		missing := errors.Is(err, gorm.ErrRecordNotFound)
		if err != nil && !missing {
			return err
		}
		childMeter := row.ChildMeter || (missing && sess.hasCompleteChildren())
		if childMeter {
			if !sess.hasCompleteChildren() {
				return nil // Never switch counter units mid-session.
			}
			if missing {
				row = model.L2TPSession{Name: sess.Identity, Interface: iface, RemoteIp: sess.UniqueId, ConnectedAt: nowSec, ChildMeter: true}
				if err := tx.Create(&row).Error; err != nil {
					return err
				}
			}
			for _, child := range sess.children {
				if err := foldIKEv2Child(tx, name, child, nowMs); err != nil {
					return err
				}
			}
			return tx.Model(&row).Update("updated_at", nowMs).Error
		}
		var dRx, dTx int64
		if missing {
			dRx, dTx = sess.BytesIn, sess.BytesOut
			row = model.L2TPSession{
				Name: sess.Identity, Interface: iface, RemoteIp: sess.UniqueId, ConnectedAt: nowSec,
				LastRx: sess.BytesIn, LastTx: sess.BytesOut, UpdatedAt: nowMs,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		} else {
			dRx = counterDelta(row.LastRx, sess.BytesIn)
			dTx = counterDelta(row.LastTx, sess.BytesOut)
			if err := tx.Model(&row).Updates(map[string]any{
				"last_rx": sess.BytesIn, "last_tx": sess.BytesOut, "updated_at": nowMs,
			}).Error; err != nil {
				return err
			}
		}
		return addVPNBytes(tx, &model.L2TPUser{}, name, dRx, dTx)
	})
}

// SetClientInbounds replaces a client's stored inbound entitlement (ids
// across the ikev2 + l2tp kinds) and re-renders the secrets files so the
// change takes effect on the next login.
func (s *L2TPService) SetClientInbounds(name string, ids []int) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.L2TPUser
	if err := db.Where("name = ?", strings.TrimSpace(name)).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}
	oldStored := user.InboundIds
	if err := db.Model(&user).Update("inbound_ids", model.FormatInboundIds(ids)).Error; err != nil {
		return err
	}
	// Keep the row-traffic baselines in step with the entitlement
	// change (gains baseline at current counters, losses drop).
	syncVpnUserBaselines(vpnBaselineUserIPsec, "", user.Name,
		oldStored, model.FormatInboundIds(ids), user.Up, user.Down)
	// fixed12: secrets convergence moves to the durable client-sync queue.
	return EnqueueModuleClientSync(model.VpnInboundKindL2TP, user.Name, false)
}

// --- service-level artifact builders (used by the controller) --------------

// ResolveIPSecInbound resolves an inbound reference (id, name or empty for
// the default) within one IPsec kind.
func (s *L2TPService) ResolveIPSecInbound(kind, ref string) (*model.VpnInbound, error) {
	return NewVpnInboundService().ResolveInboundByRef(kind, ref)
}

// IKEv2ServerFor returns the public server address + remote identifier for
// an IKEv2 inbound (inbound RemoteHost wins, then the module remote host).
func (s *L2TPService) IKEv2ServerFor(ib *model.VpnInbound) (server, remoteId string) {
	server = ikev2ConfiguredHost(ib, loadL2TPSettings().remoteHost())
	// A Host attached to this inbound overrides the connect address; its
	// SNI, when set, becomes the remote identity (the name the client
	// expects the gateway to present), mirroring how Xray hosts split
	// address and SNI.
	if addr, _, sni, ok := VpnInboundHostOverride(ib); ok {
		server = addr
		if sni != "" {
			return server, sni
		}
	}
	return server, server
}

// GenerateIKEv2MobileConfigFor builds the IKEv2 .mobileconfig for one user
// on one inbound, embedding that inbound's server cert when present.
func (s *L2TPService) GenerateIKEv2MobileConfigFor(user *model.L2TPUser, ib *model.VpnInbound) (string, error) {
	if err := s.ensureIKEv2InboundCert(ib); err != nil {
		// Cert generation is best effort: a profile without the cert
		// payload still works where the cert is otherwise trusted.
		_ = err
	}
	der, _ := s.GetIKEv2CertDER(ib)
	server, remoteId := s.IKEv2ServerFor(ib)
	return GenerateIKEv2MobileConfig(server, remoteId, user.Name, user.Password, der), nil
}

// GenerateSSwanProfileFor builds the strongSwan Android profile for one
// user on one IKEv2 inbound.
func (s *L2TPService) GenerateSSwanProfileFor(user *model.L2TPUser, ib *model.VpnInbound) (string, error) {
	der, _ := s.GetIKEv2CertDER(ib)
	server, _ := s.IKEv2ServerFor(ib)
	name := "NOVA IKEv2"
	if ib != nil && ib.Remark != "" {
		name = ib.Remark
	} else if ib != nil {
		name = "NOVA " + ib.Name
	}
	return GenerateSSwanProfile(name, server, user.Name, user.Password, der), nil
}

// GenerateIKEv2ScriptFor builds the Windows IKEv2 PowerShell setup script.
func (s *L2TPService) GenerateIKEv2ScriptFor(user *model.L2TPUser, ib *model.VpnInbound) (string, error) {
	if err := s.ensureIKEv2InboundCert(ib); err != nil {
		_ = err
	}
	der, err := s.GetIKEv2CertDER(ib)
	if err != nil {
		return "", fmt.Errorf("IKEv2 server certificate unavailable: %w", err)
	}
	server, _ := s.IKEv2ServerFor(ib)
	name := "NOVA IKEv2"
	if ib != nil && !ib.IsDefault {
		name = "NOVA IKEv2 " + ib.Name
	}
	return GenerateIKEv2PowerShell(name, server, base64.StdEncoding.EncodeToString(der)), nil
}

// GenerateL2TPScriptFor builds the Windows L2TP PowerShell setup script
// using the effective (per-inbound, module-fallback) PSK.
func (s *L2TPService) GenerateL2TPScriptFor(user *model.L2TPUser) (string, error) {
	_, l2tpInbound := loadIPSecInbounds()
	psk := effectiveL2TPPSK(l2tpInbound)
	if psk == "" {
		return "", errors.New("L2TP PSK is not configured")
	}
	st := loadL2TPSettings()
	server := st.remoteHost()
	if l2tpInbound != nil && strings.TrimSpace(l2tpInbound.RemoteHost) != "" {
		server = strings.TrimSpace(l2tpInbound.RemoteHost)
	}
	if addr, _, _, ok := VpnInboundHostOverride(l2tpInbound); ok {
		server = addr
	}
	return GenerateL2TPPowerShell("NOVA L2TP", server, psk), nil
}

// hasIPSecRegistry reports whether any IPsec-kind inbound row exists
// (any enable state). It is the registry-exists measure shared by the
// config branch choice and the secrets entitlement: a registry holding
// only disabled rows is still a registry — the legacy no-registry
// fallback (render everything, entitle everyone) must not resurrect a
// disabled inbound.
func hasIPSecRegistry() bool {
	all, err := NewVpnInboundService().ListInbounds("")
	if err != nil {
		return false
	}
	for _, ib := range all {
		if model.IsIPsecKind(ib.Kind) {
			return true
		}
	}
	return false
}

// l2tpInboundDisabled reports whether the registry exists but the L2TP
// inbound is not serving: deleted, or present but disabled. With no
// registry at all (pre-migration) L2TP is served by the legacy module
// path, so this is false.
func l2tpInboundDisabled() bool {
	if !hasIPSecRegistry() {
		return false
	}
	_, l2tpInbound := loadIPSecInbounds()
	return l2tpInbound == nil || !l2tpInbound.Enable
}

// configuredIPSecConnNames returns the strongSwan conn names the current
// registry wants loaded: one per enabled IKEv2 inbound plus L2TP-IPSec
// when the L2TP inbound is enabled. With no registry the legacy pair is
// wanted. Pure — unit tested.
func configuredIPSecConnNames(ikev2 []model.VpnInbound, l2tp *model.VpnInbound, hasRegistry bool) map[string]bool {
	out := map[string]bool{}
	if !hasRegistry {
		out["IKEv2-EAP"] = true
		out["L2TP-IPSec"] = true
		return out
	}
	for i := range ikev2 {
		out[ikev2ConnName(&ikev2[i])] = true
	}
	if l2tp != nil && l2tp.Enable {
		out["L2TP-IPSec"] = true
	}
	return out
}

// staleIPSecSessions selects the live SAs whose conn is no longer
// configured (inbound disabled or deleted). Pure — unit tested.
func staleIPSecSessions(live []IPSecLiveSession, configured map[string]bool) []IPSecLiveSession {
	var out []IPSecLiveSession
	for _, sess := range live {
		if !configured[sess.ConnName] {
			out = append(out, sess)
		}
	}
	return out
}

// downStaleIPSecSAs downs the live SAs of conns the registry no longer
// wants (inbound disabled/deleted). A plain `ipsec reload` never drops
// established SAs, so without this a disabled inbound's sessions survive
// indefinitely (defect 3b) and their CHILD/VIP lease lingers to break
// the first reconnect after re-enable (finding A). Best effort and
// bounded: a failure here must not fail the resync — the periodic job
// repeats the sweep as a backstop.
func (s *L2TPService) downStaleIPSecSAs(want map[string]bool) {
	// 15s, not 5s: the privileged-exec systemd-run probe alone budgets
	// 8s (systemdRunProbeTimeout), so a 5s caller context lets a slow
	// probe starve the direct-exec fallback entirely.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := execModulePrivileged(ctx, "ipsec", "statusall")
	if err != nil {
		logger.Warningf("l2tp: ipsec statusall failed, stale SAs not torn down: %v", err)
		return
	}
	for _, sess := range staleIPSecSessions(ParseIPSecStatusAll(string(out)), want) {
		downCtx, downCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err := execModulePrivileged(downCtx, "ipsec", "down", sess.ConnName+"["+sess.UniqueId+"]")
		downCancel()
		if err != nil {
			logger.Warningf("l2tp: ipsec down %s[%s] failed: %v", sess.ConnName, sess.UniqueId, err)
		} else {
			logger.Warningf("l2tp: tore down stale SA %s[%s] (conn no longer configured)", sess.ConnName, sess.UniqueId)
		}
	}
}

// ResyncDaemon re-renders every daemon-facing file (ipsec.conf, secrets,
// chap-secrets, xl2tpd/PPP) from the current registry + DB and reloads
// strongSwan's secrets. Called after any inbound change.
//
// Cycle-2: a re-render that CHANGES the conn/CHILD content also
// RESTARTS charon (see restartCharonForConnChange). A plain `ipsec
// reload` re-reads the file but does not reliably apply CHILD
// traffic-selector changes to the running daemon — on Turkey an
// enable of 20/21 re-rendered the exclusion list (visible in
// statusall) yet the IKEv2 dial still failed TS_UNACCEPTABLE, and the
// identical on-disk config only established a CHILD after a
// `systemctl restart strongswan-starter`. The restart runs only when
// the rendered ipsec.conf bytes actually changed, so routine syncs
// (secrets-only, or an unchanged render) never drop established SAs.
func (s *L2TPService) ResyncDaemon() error {
	// Desired conn set FIRST: the stale-SA teardown below must run
	// while the removed conns are still loaded in charon — the reload
	// inside SyncSecrets unloads them, after which `ipsec down` cannot
	// find the SA to tear down.
	ikev2Inbounds, l2tpInbound := loadIPSecInbounds()
	wantConns := configuredIPSecConnNames(ikev2Inbounds, l2tpInbound, hasIPSecRegistry())
	prevConf, _ := os.ReadFile(l2tpIPSecConfPath)
	if err := s.writeDaemonConfigs(); err != nil {
		return err
	}
	confChanged := false
	if newConf, err := os.ReadFile(l2tpIPSecConfPath); err == nil {
		confChanged = !bytes.Equal(prevConf, newConf)
	}
	// Every registry change re-renders the stack; repair the accounting
	// hooks here too so a hook-less host is fixed by any inbound
	// add/update/delete/clone, not only by the periodic job.
	s.ensureL2TPAccountingHooksBestEffort()
	// Tear down live SAs of conns the registry no longer wants, before
	// the reload unloads those conns (defect 3b + finding A).
	s.downStaleIPSecSAs(wantConns)
	if err := s.SyncSecrets(); err != nil {
		return err
	}
	// CHILD/conn content changed on disk: reload alone does not apply
	// it (see the ResyncDaemon doc comment) — restart charon and
	// verify the wanted conns are loaded in the fresh daemon.
	if confChanged {
		if err := s.restartCharonForConnChange(wantConns); err != nil {
			return err
		}
	}
	ensureIPSecFirewall(s.effectiveSubnet(), ikev2NATSubnets(loadL2TPSettings().Subnet))
	// A disabled (or deleted) L2TP inbound serves nothing: kill every
	// live PPP session now; the periodic job repeats the sweep as a
	// backstop until none remain. IKEv2 SAs are untouched — killing by
	// PPP interface cannot reach them (cross-kind isolation).
	if l2tpInboundDisabled() {
		s.KillAllL2TPClients()
	}
	return nil
}

var ipsecSummary = regexp.MustCompile("Security Associations [(]([0-9]+) up, ([0-9]+) connecting[)]:")

func completeIPSecSnapshot(output string, sessions []IPSecLiveSession) bool {
	summary := ipsecSummary.FindStringSubmatch(output)
	if summary == nil {
		return false
	}
	up, err := strconv.Atoi(summary[1])
	if err != nil || up != len(sessions) {
		return false
	}
	connecting, err := strconv.Atoi(summary[2])
	if err != nil || connecting != len(pendingIPSecSAs(output)) {
		return false
	}
	for _, session := range sessions {
		if strings.HasPrefix(session.ConnName, "IKEv2-") && (session.Identity == "" || !session.hasRx || !session.hasTx) {
			return false
		}
	}
	return true
}
