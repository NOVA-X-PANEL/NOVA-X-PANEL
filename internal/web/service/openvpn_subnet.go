package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

const legacyOpenVPNSubnet = "10.8.0.0/24"

// Hold this lock through the registry write so simultaneous requests on
// either OpenVPN surface cannot reserve the same subnet.
var openVPNSubnetMu sync.Mutex

func openVPNSubnetPrefix(value string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(value))
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() < 1 || prefix.Bits() > 29 {
		return netip.Prefix{}, fmt.Errorf("invalid OpenVPN IPv4 subnet %q: use a CIDR with a prefix length between 1 and 29", value)
	}
	return prefix.Masked(), nil
}

func chooseOpenVPNSubnet(value string, occupied []netip.Prefix) (string, error) {
	conflict := func(candidate netip.Prefix) (netip.Prefix, bool) {
		for _, prefix := range occupied {
			if candidate.Overlaps(prefix) {
				return prefix, true
			}
		}
		return netip.Prefix{}, false
	}
	if strings.TrimSpace(value) != "" {
		candidate, err := openVPNSubnetPrefix(value)
		if err != nil {
			return "", err
		}
		if prefix, ok := conflict(candidate); ok {
			return "", fmt.Errorf("OpenVPN subnet %s overlaps %s; enter a separate subnet", candidate, prefix)
		}
		return candidate.String(), nil
	}
	for _, block := range [][2]byte{{10, 8}, {172, 30}} {
		for third := 0; third < 256; third++ {
			addr := netip.AddrFrom4([4]byte{block[0], block[1], byte(third), 0})
			candidate := netip.PrefixFrom(addr, 24)
			if _, ok := conflict(candidate); !ok {
				return candidate.String(), nil
			}
		}
	}
	return "", fmt.Errorf("no free OpenVPN subnet in 10.8.0.0/16 or 172.30.0.0/16; enter a separate subnet")
}

func openVPNSubnetFromConfig(data []byte) []netip.Prefix {
	var prefixes []netip.Prefix
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		switch fields[0] {
		case "server", "server-bridge", "ifconfig":
		default:
			continue
		}
		addr, err := netip.ParseAddr(strings.Trim(fields[1], "\"'"))
		mask := net.ParseIP(strings.Trim(fields[2], "\"'")).To4()
		if err != nil || !addr.Is4() || mask == nil {
			continue
		}
		bits, total := net.IPMask(mask).Size()
		if total == 32 && bits > 0 {
			prefixes = append(prefixes, netip.PrefixFrom(addr, bits).Masked())
		}
	}
	return prefixes
}

// Both systemd layouts are used by standalone OpenVPN installs. Read
// their conventional server configs even if their daemons are stopped.
func configuredOpenVPNSubnets(dirs []string, skip string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			if entry.IsDir() || filepath.Ext(path) != ".conf" || path == skip {
				continue
			}
			info, err := os.Stat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			prefixes = append(prefixes, openVPNSubnetFromConfig(data)...)
		}
	}
	return prefixes, nil
}

func hostOpenVPNSubnets(skip string) ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var prefixes []netip.Prefix
	for _, addr := range addrs {
		if prefix, err := netip.ParsePrefix(addr.String()); err == nil && prefix.Addr().Is4() {
			prefixes = append(prefixes, prefix.Masked())
		}
	}
	if runtime.GOOS != "linux" {
		return prefixes, nil
	}
	configured, err := configuredOpenVPNSubnets([]string{"/etc/openvpn", defaultServerDir}, skip)
	if err != nil {
		return nil, err
	}
	prefixes = append(prefixes, configured...)
	// Interface addresses cover connected networks. Linux route tables
	// also contain routed LAN, tunnel and policy-routing destinations.
	ip, err := exec.LookPath("ip")
	if err != nil {
		return prefixes, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, ip, "-j", "-4", "route", "show", "table", "all").Output()
	if err != nil {
		return nil, err
	}
	var routes []struct {
		Destination string `json:"dst"`
	}
	if err := json.Unmarshal(raw, &routes); err != nil {
		return nil, err
	}
	for _, route := range routes {
		if prefix, err := netip.ParsePrefix(route.Destination); err == nil && prefix.Bits() > 0 {
			prefixes = append(prefixes, prefix.Masked())
		} else if addr, err := netip.ParseAddr(route.Destination); err == nil && addr.Is4() {
			prefixes = append(prefixes, netip.PrefixFrom(addr, 32))
		}
	}
	return prefixes, nil
}

func reserveOpenVPNSubnet(db *gorm.DB, value string, currentID int, currentConfig string) (string, error) {
	var inbounds []model.VpnInbound
	if err := db.Find(&inbounds).Error; err != nil {
		return "", err
	}
	occupied, err := hostOpenVPNSubnets(currentConfig)
	if err != nil {
		return "", fmt.Errorf("could not inspect host networks for OpenVPN subnet overlap: %w", err)
	}
	for i := range inbounds {
		ib := &inbounds[i]
		if ib.Id == currentID {
			continue
		}
		prefix, err := netip.ParsePrefix(strings.TrimSpace(EffectiveVpnInboundSubnet(ib)))
		if err == nil && prefix.Addr().Is4() && prefix.Bits() > 0 {
			occupied = append(occupied, prefix.Masked())
		} else if ib.Kind == model.VpnInboundKindOpenVPN {
			// Existing invalid or empty values use this fallback at runtime.
			occupied = append(occupied, netip.MustParsePrefix(legacyOpenVPNSubnet))
		}
	}
	return chooseOpenVPNSubnet(value, occupied)
}

func validateOpenVPNSubnetChange(db *gorm.DB, current *model.VpnInbound, subnet string) error {
	var users []model.OpenVPNUser
	if err := db.Where("static_ip <> ''").Find(&users).Error; err != nil {
		return err
	}
	if len(users) == 0 {
		return nil
	}
	var siblings []model.VpnInbound
	if err := db.Where("kind = ?", model.VpnInboundKindOpenVPN).Find(&siblings).Error; err != nil {
		return err
	}
	for _, user := range users {
		if UserEntitledTo(user.InboundIds, current, siblings) && ValidateOpenVPNStaticIp(user.StaticIp, subnet) != nil {
			return fmt.Errorf("an assigned OpenVPN static IP is outside the usable static range of %s; update static assignments first", subnet)
		}
	}
	return nil
}
