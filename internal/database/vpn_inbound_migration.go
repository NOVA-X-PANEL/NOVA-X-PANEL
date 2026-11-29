package database

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// migrateVpnDefaultInbounds performs the purely additive multi-inbound
// migration for the standalone VPN modules (OpenVPN, OpenConnect,
// L2TP/IPsec):
//
//   - For every module kind that has no default VpnInbound yet, one is
//     created from the module's CURRENT live parameters (settings table,
//     plus a best-effort probe of the live OpenVPN server.conf), so the
//     daemon configuration that existing users already run on is preserved
//     exactly: OpenVPN keeps port 1194 + its CA/certs (the default inbound
//     maps onto the legacy on-disk layout), OpenConnect keeps its port and
//     certificate, L2TP keeps its PSK.
//   - Every module user whose inbound_ids is still empty is explicitly
//     assigned to the default inbound(s) of its module.
//
// The migration never deletes or rewrites existing rows beyond filling the
// new inbound_ids column, and it is idempotent — it runs on every boot and
// no-ops once defaults exist and all users are assigned.
func migrateVpnDefaultInbounds() error {
	if db == nil || !db.Migrator().HasTable(&model.VpnInbound{}) {
		return nil
	}
	settings := vpnMigrationSettings()

	defaults := map[string]*model.VpnInbound{}
	for _, kind := range []string{
		model.VpnInboundKindOpenVPN,
		model.VpnInboundKindOpenConnect,
		model.VpnInboundKindIKEv2,
		model.VpnInboundKindL2TP,
	} {
		ib, err := ensureDefaultVpnInbound(kind, settings)
		if err != nil {
			return err
		}
		defaults[kind] = ib
	}

	// Assign existing users to their module's default inbound(s).
	if err := assignVpnUsersToDefault(&model.OpenVPNUser{}, []int{defaults[model.VpnInboundKindOpenVPN].Id}); err != nil {
		return err
	}
	if err := assignVpnUsersToDefault(&model.OpenConnectUser{}, []int{defaults[model.VpnInboundKindOpenConnect].Id}); err != nil {
		return err
	}
	// One L2TPUser credential set serves the whole IPsec stack: the default
	// IKEv2 inbound plus the single L2TP inbound.
	if err := assignVpnUsersToDefault(&model.L2TPUser{}, []int{
		defaults[model.VpnInboundKindIKEv2].Id,
		defaults[model.VpnInboundKindL2TP].Id,
	}); err != nil {
		return err
	}
	return nil
}

// ensureDefaultVpnInbound returns the kind's default inbound, creating it
// from the module's current parameters when missing.
func ensureDefaultVpnInbound(kind string, settings map[string]string) (*model.VpnInbound, error) {
	var existing model.VpnInbound
	err := db.Where("kind = ? AND is_default = ?", kind, true).First(&existing).Error
	if err == nil {
		return &existing, nil
	}
	ib := buildDefaultVpnInbound(kind, settings)
	if err := db.Create(ib).Error; err != nil {
		return nil, err
	}
	return ib, nil
}

// assignVpnUsersToDefault fills inbound_ids on every row of the given user
// model whose entitlement is still empty.
func assignVpnUsersToDefault(userModel any, defaultIds []int) error {
	if !db.Migrator().HasTable(userModel) || !db.Migrator().HasColumn(userModel, "inbound_ids") {
		return nil
	}
	encoded := model.FormatInboundIds(defaultIds)
	return db.Model(userModel).
		Where("inbound_ids IS NULL OR inbound_ids = ''").
		Update("inbound_ids", encoded).Error
}

// vpnMigrationSettings loads the subset of module settings the migration
// needs. Missing keys simply stay absent (zero values downstream).
func vpnMigrationSettings() map[string]string {
	out := map[string]string{}
	if !db.Migrator().HasTable(&model.Setting{}) {
		return out
	}
	keys := []string{
		"openvpn_server_port", "openvpn_proto", "openvpn_remote_host", "openvpn_remote_port",
		"openconnect_tcp_port", "openconnect_udp_port", "openconnect_subnet",
		"openconnect_remote_host", "openconnect_remote_port", "openconnect_camouflage_secret",
		"l2tp_psk", "l2tp_subnet", "l2tp_dns1", "l2tp_dns2", "l2tp_remote_host",
	}
	var rows []model.Setting
	if err := db.Where("key IN ?", keys).Find(&rows).Error; err != nil {
		return out
	}
	for _, r := range rows {
		out[r.Key] = r.Value
	}
	return out
}

func settingInt(settings map[string]string, key string, fallback int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(settings[key])); err == nil && v > 0 {
		return v
	}
	return fallback
}

// buildDefaultVpnInbound constructs the default inbound for a module kind
// from the module's current settings, preserving live parameters.
func buildDefaultVpnInbound(kind string, settings map[string]string) *model.VpnInbound {
	ib := &model.VpnInbound{Kind: kind, Enable: true, IsDefault: true}
	switch kind {
	case model.VpnInboundKindOpenVPN:
		ib.Name = "server" // the legacy openvpn-server@server instance name
		ib.Remark = "Default"
		ib.Port = settingInt(settings, "openvpn_server_port", 1194)
		ib.Proto = "tcp"
		if p := strings.ToLower(strings.TrimSpace(settings["openvpn_proto"])); p != "" {
			ib.Proto = p
		}
		ib.Subnet = "10.8.0.0/24"
		ib.RemoteHost = settings["openvpn_remote_host"]
		ib.RemotePort = settingInt(settings, "openvpn_remote_port", 0)
		authMode, tlsCrypt := probeOpenVPNServerConf(ib)
		ib.Settings = mustJSON(map[string]any{
			"authMode":        authMode,
			"tlsCrypt":        tlsCrypt,
			"extraDirectives": "",
		})
	case model.VpnInboundKindOpenConnect:
		ib.Name = "default"
		ib.Remark = "Default"
		ib.Port = settingInt(settings, "openconnect_tcp_port", 443)
		ib.Subnet = strings.TrimSpace(settings["openconnect_subnet"])
		if ib.Subnet == "" {
			ib.Subnet = "10.11.0.0/24"
		}
		ib.RemoteHost = settings["openconnect_remote_host"]
		ib.RemotePort = settingInt(settings, "openconnect_remote_port", 0)
		ib.Settings = mustJSON(map[string]any{
			"udpPort":           settingInt(settings, "openconnect_udp_port", ib.Port),
			"dtls":              true,
			"ciscoClientCompat": true,
			"camouflageSecret":  settings["openconnect_camouflage_secret"],
			"idleTimeout":       0,
			"dpd":               0,
			"mobileDpd":         0,
			"cookieTimeout":     300,
		})
	case model.VpnInboundKindIKEv2:
		ib.Name = "ikev2"
		ib.Remark = "Default"
		ib.RemoteHost = settings["l2tp_remote_host"]
		ib.Settings = "{}"
	case model.VpnInboundKindL2TP:
		ib.Name = "l2tp"
		ib.Remark = "Default"
		ib.Subnet = strings.TrimSpace(settings["l2tp_subnet"])
		if ib.Subnet == "" {
			ib.Subnet = "10.12.0.0/24"
		}
		ib.RemoteHost = settings["l2tp_remote_host"]
		ib.Settings = mustJSON(map[string]any{
			"psk":  settings["l2tp_psk"],
			"dns1": settings["l2tp_dns1"],
			"dns2": settings["l2tp_dns2"],
		})
	}
	return ib
}

// probeOpenVPNServerConf best-effort reads the live OpenVPN server config so
// the default inbound mirrors the parameters the daemon actually runs with
// (the settings table only records them after an admin saves the form).
// Any read failure leaves the settings-derived values untouched.
func probeOpenVPNServerConf(ib *model.VpnInbound) (authMode string, tlsCrypt bool) {
	authMode = "userpass" // the legacy module always rendered auth-user-pass-verify
	data, err := os.ReadFile("/etc/openvpn/server/server.conf")
	if err != nil {
		return authMode, false
	}
	text := string(data)
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "port":
			if v, err := strconv.Atoi(fields[1]); err == nil && v > 0 {
				ib.Port = v
			}
		case "proto":
			if strings.HasPrefix(fields[1], "udp") {
				ib.Proto = "udp"
			} else {
				ib.Proto = "tcp"
			}
		case "tls-crypt":
			tlsCrypt = true
		}
	}
	switch {
	case strings.Contains(text, "verify-client-cert none"):
		authMode = "userpass"
	case strings.Contains(text, "auth-user-pass-verify"):
		authMode = "certpass"
	default:
		authMode = "cert"
	}
	return authMode, tlsCrypt
}

func mustJSON(v map[string]any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(data)
}
