package database

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"strconv"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// VpnBootstrappedSettingKey is the settings-table marker recording that
// a VPN module kind's registry has been initialised at least once (its
// default inbound was created by this migration, or an existing
// registry was observed on upgrade). It is what separates a genuinely
// fresh install (bootstrap the kind's default) from a panel whose admin
// deliberately deleted the kind's last inbound (the bootstrap must NOT
// undo that delete by recreating a default on the next boot). The
// OpenVPN key covers the INBOUND scope; the module scope has its own
// marker (openvpn_module_bootstrapped, owned by the OpenVPN service).
// The service package persists the same keys when an admin deletes an
// inbound, so a delete is honoured even before the next migration run.
func VpnBootstrappedSettingKey(kind string) string {
	return "vpn_bootstrapped_" + kind
}

// vpnSettingValue reads one settings row (the migration's own accessor;
// the service package has its own).
func vpnSettingValue(key string) (string, bool) {
	if !db.Migrator().HasTable(&model.Setting{}) {
		return "", false
	}
	var s model.Setting
	if err := db.Where("key = ?", key).First(&s).Error; err != nil {
		return "", false
	}
	return s.Value, true
}

// setVpnSettingValue upserts one settings row.
func setVpnSettingValue(key, value string) error {
	var s model.Setting
	if err := db.Where("key = ?", key).First(&s).Error; err == nil {
		return db.Model(&s).Update("value", value).Error
	}
	return db.Create(&model.Setting{Key: key, Value: value}).Error
}

// vpnKindInitialized reports whether a module kind's registry has ever
// been initialised, persisting the marker when initialisation is
// observed on an upgrade from a marker-less build. A kind counts as
// initialised when its marker is already set, or when the registry
// shows the multi-inbound system has run for it: a default inbound
// exists, any inbound of the kind exists, or any of the kind's users
// carries an assigned (non-empty) entitlement — the footprint the first
// migration run leaves behind. A pre-multi-inbound install has none of
// these (its users' entitlement column is still empty), so it is NOT
// initialised and still receives its defaults below.
func vpnKindInitialized(kind string) (bool, error) {
	if v, ok := vpnSettingValue(VpnBootstrappedSettingKey(kind)); ok && v == "1" {
		return true, nil
	}
	observed := false
	inboundQ := db.Model(&model.VpnInbound{}).Where("kind = ?", kind)
	if kind == model.VpnInboundKindOpenVPN {
		// The migration manages the inbound scope's registry; module
		// scope rows are the module surface's own world.
		inboundQ = inboundQ.Where("scope = ?", model.VpnScopeInbound)
	}
	var inboundCount int64
	if err := inboundQ.Count(&inboundCount).Error; err != nil {
		return false, err
	}
	if inboundCount > 0 {
		observed = true
	} else {
		assigned, err := vpnKindHasAssignedUsers(kind)
		if err != nil {
			return false, err
		}
		observed = assigned
	}
	if observed {
		// Best effort: failing to persist only means the observation
		// is repeated on the next boot, which reaches the same result.
		_ = setVpnSettingValue(VpnBootstrappedSettingKey(kind), "1")
		return true, nil
	}
	return false, nil
}

// vpnKindHasAssignedUsers reports whether any user row of the kind
// carries a non-empty inbound entitlement. For OpenVPN only
// inbound-scope users count (module users belong to the module
// surface's own bootstrap).
func vpnKindHasAssignedUsers(kind string) (bool, error) {
	type probe struct {
		model   any
		ovpnRow bool
	}
	var p probe
	switch kind {
	case model.VpnInboundKindOpenVPN:
		p = probe{model: &model.OpenVPNUser{}, ovpnRow: true}
	case model.VpnInboundKindOpenConnect:
		p = probe{model: &model.OpenConnectUser{}}
	default: // ikev2 + l2tp share the L2TPUser table
		p = probe{model: &model.L2TPUser{}}
	}
	if !db.Migrator().HasTable(p.model) || !db.Migrator().HasColumn(p.model, "inbound_ids") {
		return false, nil
	}
	q := db.Model(p.model).Where("inbound_ids IS NOT NULL AND inbound_ids <> '' AND inbound_ids <> '[]'")
	if p.ovpnRow && db.Migrator().HasColumn(p.model, "scope") {
		q = q.Where("scope = ?", model.VpnScopeInbound)
	}
	var count int64
	if err := q.Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// migrateVpnDefaultInbounds performs the purely additive multi-inbound
// migration for the standalone VPN modules (OpenVPN, OpenConnect,
// L2TP/IPsec):
//
//   - For every module kind that has no default VpnInbound yet AND has
//     never been initialised, one is created from the module's CURRENT
//     live parameters (settings table, plus a best-effort probe of the
//     live OpenVPN server.conf), so the daemon configuration that
//     existing users already run on is preserved exactly: OpenVPN keeps
//     port 1194 + its CA/certs (the default inbound maps onto the
//     legacy on-disk layout), OpenConnect keeps its port and
//     certificate, L2TP keeps its PSK.
//   - A kind that HAS been initialised (see vpnKindInitialized) but
//     currently has no inbounds was emptied deliberately by an admin:
//     it is left empty. Deleting the last inbound of a kind survives
//     restarts.
//   - Every module user whose inbound_ids is still empty is explicitly
//     assigned to the default inbound(s) of its module (only for kinds
//     that have a default after the pass above).
//
// The migration never deletes or rewrites existing rows beyond filling
// the new inbound_ids column, and it is idempotent — it runs on every
// boot and no-ops once defaults exist and all users are assigned.
func migrateVpnDefaultInbounds() error {
	if db == nil || !db.Migrator().HasTable(&model.VpnInbound{}) {
		return nil
	}
	// OpenVPN surface split: every pre-existing OpenVPN registry row and
	// user belongs to the INBOUND side (they were created for the unified
	// system); the legacy module section bootstraps its own scope lazily
	// on first use. Backfilling before the default-inbound pass keeps
	// that pass resolving the inbound scope's default.
	if err := backfillOpenVPNScope(); err != nil {
		return err
	}
	if err := normalizeIPsecInboundPorts(); err != nil {
		return err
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

	// Assign existing users to their module's default inbound(s). For
	// OpenVPN only inbound-scope users are assigned (to the inbound
	// scope's default): module-scope users resolve to the module
	// scope's default at runtime and must never be pointed at the
	// inbound side's rows. Kinds left empty on purpose have no default
	// to assign to and are skipped.
	if def := defaults[model.VpnInboundKindOpenVPN]; def != nil {
		if err := assignOpenVPNUsersToDefault(def.Id); err != nil {
			return err
		}
	}
	if def := defaults[model.VpnInboundKindOpenConnect]; def != nil {
		if err := assignVpnUsersToDefault(&model.OpenConnectUser{}, []int{def.Id}); err != nil {
			return err
		}
	}
	// One L2TPUser credential set serves the whole IPsec stack: the default
	// IKEv2 inbound plus the single L2TP inbound (whichever of them exist).
	var ipsecDefaults []int
	for _, kind := range []string{model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP} {
		if def := defaults[kind]; def != nil {
			ipsecDefaults = append(ipsecDefaults, def.Id)
		}
	}
	if len(ipsecDefaults) > 0 {
		if err := assignVpnUsersToDefault(&model.L2TPUser{}, ipsecDefaults); err != nil {
			return err
		}
	}
	return nil
}

// backfillOpenVPNScope assigns the inbound scope to every OpenVPN
// registry row and user that predates the surface split. It only touches
// rows whose scope is still empty, so it is idempotent and never moves a
// row the module side created for itself.
func backfillOpenVPNScope() error {
	if db.Migrator().HasTable(&model.VpnInbound{}) && db.Migrator().HasColumn(&model.VpnInbound{}, "scope") {
		if err := db.Model(&model.VpnInbound{}).
			Where("kind = ? AND (scope IS NULL OR scope = '')", model.VpnInboundKindOpenVPN).
			Update("scope", model.VpnScopeInbound).Error; err != nil {
			return err
		}
	}
	if db.Migrator().HasTable(&model.OpenVPNUser{}) && db.Migrator().HasColumn(&model.OpenVPNUser{}, "scope") {
		if err := db.Model(&model.OpenVPNUser{}).
			Where("scope IS NULL OR scope = ''").
			Update("scope", model.VpnScopeInbound).Error; err != nil {
			return err
		}
	}
	return nil
}

// normalizeIPsecInboundPorts rewrites the registry Port of IKEv2/L2TP
// rows stored as 0 (every IPsec row written before the port was recorded)
// to 500, the IKE port both protocols actually use. Only port = 0 rows of
// the two IPsec kinds are touched — OpenVPN/OpenConnect rows keep their
// real configured ports, and an IPsec row carrying any other value is
// left as stored. Idempotent: once rewritten, the predicate matches
// nothing.
func normalizeIPsecInboundPorts() error {
	return db.Model(&model.VpnInbound{}).
		Where("kind IN ? AND port = ?", []string{model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP}, 0).
		Update("port", model.VpnInboundIPsecPort).Error
}


// generateL2TPPSK returns a fresh random L2TP pre-shared key. A default
// L2TP inbound created without one can never work: ipsec.secrets carries
// no PSK and the Apple profile generator refuses to render ("L2TP PSK is
// not configured"), so iOS reports the shared secret as missing.
func generateL2TPPSK() string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	for i, b := range buf {
		buf[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(buf)
}

// ensureL2TPInboundPSK repairs a default L2TP inbound whose stored PSK
// is empty (fresh installs bootstrapped before any PSK existed) by
// generating and persisting one. A configured PSK is left untouched.
func ensureL2TPInboundPSK(ib *model.VpnInbound) {
	if ib == nil || ib.Kind != model.VpnInboundKindL2TP {
		return
	}
	settings := map[string]any{}
	_ = json.Unmarshal([]byte(ib.Settings), &settings)
	if psk, _ := settings["psk"].(string); strings.TrimSpace(psk) != "" {
		return
	}
	if v, ok := vpnSettingValue("l2tp_psk"); ok && strings.TrimSpace(v) != "" {
		settings["psk"] = strings.TrimSpace(v)
	} else {
		settings["psk"] = generateL2TPPSK()
	}
	if settings["psk"] == "" {
		return
	}
	ib.Settings = mustJSON(settings)
	_ = db.Model(ib).Update("settings", ib.Settings).Error
}


// l2tpPSKOrGenerate keeps a configured PSK and generates one otherwise.
func l2tpPSKOrGenerate(psk string) string {
	if strings.TrimSpace(psk) != "" {
		return strings.TrimSpace(psk)
	}
	return generateL2TPPSK()
}

// ensureDefaultVpnInbound returns the kind's default inbound, creating it
// from the module's current parameters when missing — but only for a
// kind that has never been initialised. An initialised kind with no
// default was emptied deliberately by an admin (every inbound deleted),
// and the pass returns (nil, nil) so the kind stays empty across
// restarts. For OpenVPN the default it manages is the INBOUND scope's
// default — the module scope's default is bootstrapped separately by
// the module surface itself, and this pass must never adopt it (the two
// scopes each own a default).
func ensureDefaultVpnInbound(kind string, settings map[string]string) (*model.VpnInbound, error) {
	var existing model.VpnInbound
	q := db.Where("kind = ? AND is_default = ?", kind, true)
	if kind == model.VpnInboundKindOpenVPN {
		q = q.Where("scope = ?", model.VpnScopeInbound)
	}
	err := q.First(&existing).Error
	if err == nil {
		// A live default is the strongest initialisation signal:
		// persist the marker so a later delete of the kind's last
		// inbound is honoured (upgrade path for marker-less builds).
		_ = setVpnSettingValue(VpnBootstrappedSettingKey(kind), "1")
		ensureL2TPInboundPSK(&existing)
		return &existing, nil
	}
	initialized, err := vpnKindInitialized(kind)
	if err != nil {
		return nil, err
	}
	if initialized {
		return nil, nil
	}
	ib := buildDefaultVpnInbound(kind, settings)
	if err := db.Create(ib).Error; err != nil {
		return nil, err
	}
	_ = setVpnSettingValue(VpnBootstrappedSettingKey(kind), "1")
	return ib, nil
}

// assignOpenVPNUsersToDefault fills inbound_ids on every INBOUND-scope
// OpenVPN user whose entitlement is still empty.
func assignOpenVPNUsersToDefault(defaultId int) error {
	if !db.Migrator().HasTable(&model.OpenVPNUser{}) || !db.Migrator().HasColumn(&model.OpenVPNUser{}, "inbound_ids") {
		return nil
	}
	encoded := model.FormatInboundIds([]int{defaultId})
	return db.Model(&model.OpenVPNUser{}).
		Where("scope = ? AND (inbound_ids IS NULL OR inbound_ids = '')", model.VpnScopeInbound).
		Update("inbound_ids", encoded).Error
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
		ib.Scope = model.VpnScopeInbound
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
		ib.Port = model.VpnInboundIPsecPort
		ib.RemoteHost = settings["l2tp_remote_host"]
		ib.Settings = "{}"
	case model.VpnInboundKindL2TP:
		ib.Name = "l2tp"
		ib.Remark = "Default"
		ib.Port = model.VpnInboundIPsecPort
		ib.Subnet = strings.TrimSpace(settings["l2tp_subnet"])
		if ib.Subnet == "" {
			ib.Subnet = "10.12.0.0/24"
		}
		ib.RemoteHost = settings["l2tp_remote_host"]
		ib.Settings = mustJSON(map[string]any{
			"psk":  l2tpPSKOrGenerate(settings["l2tp_psk"]),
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
