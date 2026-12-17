package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// Multi-inbound support for the OpenConnect (ocserv) module.
//
// The default inbound keeps the exact legacy on-disk layout so existing
// installs are untouched; every additional inbound gets its own ocserv
// instance under /etc/ocserv/instances/<name>/, driven by a systemd
// template unit (nova-oc@<name>) and addressed through its own occtl
// socket and disconnect spool.

const (
	ocInstancesDir     = "/etc/ocserv/instances"
	ocTemplateUnitPath = "/etc/systemd/system/nova-oc@.service"
	ocDefaultSocket    = "/var/run/ocserv-socket"
	ocDefaultPidFile   = "/var/run/ocserv.pid"
)

// ocRuntime is the resolved on-disk / systemd layout of one
// OpenConnect inbound.
type ocRuntime struct {
	Inbound       *model.VpnInbound
	Name          string
	IsDefault     bool
	Dir           string
	ConfPath      string
	PasswdPath    string
	PerUserDir    string
	CertPath      string
	KeyPath       string
	SocketPath    string
	ControlPath   string
	PidPath       string
	SpoolDir      string
	UnitName      string
	ConnectScript string
	DiscScript    string
}

// ocRuntime maps an inbound onto its runtime layout. A nil inbound
// (or the default one) maps onto the exact legacy layout.
func ocInboundRuntime(ib *model.VpnInbound) ocRuntime {
	if ib == nil || ib.IsDefault {
		name := "default"
		if ib != nil && ib.Name != "" {
			name = ib.Name
		}
		return ocRuntime{
			Inbound:       ib,
			Name:          name,
			IsDefault:     true,
			Dir:           ocservDir,
			ConfPath:      getOcservConfPath(),
			PasswdPath:    getOcservPasswdPath(),
			PerUserDir:    getOcservPerUserDir(),
			CertPath:      getOcservCertPath(),
			KeyPath:       ocservKeyPath,
			SocketPath:    ocDefaultSocket,
			ControlPath:   "/var/run/occtl.socket",
			PidPath:       ocDefaultPidFile,
			SpoolDir:      getOcservSpoolDir(),
			UnitName:      ocservUnitName,
			ConnectScript: ocservConnectScript,
			DiscScript:    ocservDiscScript,
		}
	}
	dir := path.Join(ocInstancesDir, ib.Name)
	return ocRuntime{
		Inbound:       ib,
		Name:          ib.Name,
		IsDefault:     false,
		Dir:           dir,
		ConfPath:      path.Join(dir, "ocserv.conf"),
		PasswdPath:    path.Join(dir, "ocpasswd"),
		PerUserDir:    path.Join(dir, "config-per-user"),
		CertPath:      path.Join(dir, "server-cert.pem"),
		KeyPath:       path.Join(dir, "server-key.pem"),
		SocketPath:    "/var/run/ocserv-socket-" + ib.Name,
		ControlPath:   "/var/run/occtl-" + ib.Name + ".socket",
		PidPath:       "/var/run/ocserv-" + ib.Name + ".pid",
		SpoolDir:      "/var/lib/x-ui/ocserv-spool-" + ib.Name,
		UnitName:      "nova-oc@" + ib.Name,
		ConnectScript: path.Join(ocservBinDir, "ocserv-connect-"+ib.Name+".sh"),
		DiscScript:    path.Join(ocservBinDir, "ocserv-disconnect-"+ib.Name+".sh"),
	}
}

func ocDefaultRuntime() ocRuntime { return ocInboundRuntime(nil) }

// OcInboundSettings is the per-inbound knob set stored in VpnInbound.Settings.
type OcInboundSettings struct {
	UdpPort           int    `json:"udpPort"`
	Dtls              bool   `json:"dtls"`
	CiscoClientCompat bool   `json:"ciscoClientCompat"`
	CamouflageSecret  string `json:"camouflageSecret"`
	IdleTimeout       int    `json:"idleTimeout"`
	Dpd               int    `json:"dpd"`
	MobileDpd         int    `json:"mobileDpd"`
	CookieTimeout     int    `json:"cookieTimeout"`
}

// parseOcInboundSettings decodes ib.Settings with the module defaults:
// DTLS on, Cisco client compat on, cookie-timeout 300, UDP port = TCP port.
func parseOcInboundSettings(ib *model.VpnInbound) OcInboundSettings {
	st := OcInboundSettings{Dtls: true, CiscoClientCompat: true, CookieTimeout: 300}
	if ib != nil {
		st.UdpPort = ib.Port
	}
	if ib == nil || strings.TrimSpace(ib.Settings) == "" {
		return st
	}
	var raw struct {
		UdpPort           *int   `json:"udpPort"`
		Dtls              *bool  `json:"dtls"`
		CiscoClientCompat *bool  `json:"ciscoClientCompat"`
		CamouflageSecret  string `json:"camouflageSecret"`
		IdleTimeout       int    `json:"idleTimeout"`
		Dpd               int    `json:"dpd"`
		MobileDpd         int    `json:"mobileDpd"`
		CookieTimeout     *int   `json:"cookieTimeout"`
	}
	if err := json.Unmarshal([]byte(ib.Settings), &raw); err != nil {
		return st
	}
	if raw.UdpPort != nil && *raw.UdpPort > 0 {
		st.UdpPort = *raw.UdpPort
	}
	if raw.Dtls != nil {
		st.Dtls = *raw.Dtls
	}
	if raw.CiscoClientCompat != nil {
		st.CiscoClientCompat = *raw.CiscoClientCompat
	}
	st.CamouflageSecret = raw.CamouflageSecret
	st.IdleTimeout = raw.IdleTimeout
	st.Dpd = raw.Dpd
	st.MobileDpd = raw.MobileDpd
	if raw.CookieTimeout != nil && *raw.CookieTimeout > 0 {
		st.CookieTimeout = *raw.CookieTimeout
	}
	return st
}

// RenderOcservConfigFor renders the ocserv.conf of one inbound instance.
// Pure function — unit tested.
func RenderOcservConfigFor(rt ocRuntime, ib *model.VpnInbound, st OcInboundSettings) string {
	port := defaultOCPort
	subnet := defaultOCSubnet
	if ib != nil {
		if ib.Port > 0 {
			port = ib.Port
		}
		if strings.TrimSpace(ib.Subnet) != "" {
			subnet = ib.Subnet
		}
	}
	if st.UdpPort <= 0 {
		st.UdpPort = port
	}
	if st.CookieTimeout <= 0 {
		st.CookieTimeout = 300
	}
	var b strings.Builder
	b.WriteString("# Managed by NOVA X Panel — do not edit by hand.\n")
	b.WriteString("auth = \"plain[passwd=" + rt.PasswdPath + "]\"\n")
	fmt.Fprintf(&b, "tcp-port = %d\n", port)
	if st.Dtls {
		fmt.Fprintf(&b, "udp-port = %d\n", st.UdpPort)
	}
	b.WriteString("run-as-user = nobody\n")
	b.WriteString("run-as-group = nogroup\n")
	fmt.Fprintf(&b, "socket-file = %s\nocctl-socket-file = %s\n", rt.SocketPath, rt.ControlPath)
	b.WriteString("server-cert = " + rt.CertPath + "\n")
	b.WriteString("server-key = " + rt.KeyPath + "\n")
	b.WriteString("device = tun\n")
	b.WriteString("ipv4-network = " + subnet + "\n")
	b.WriteString("dns = 1.1.1.1\n")
	b.WriteString("dns = 8.8.8.8\n")
	b.WriteString("route = default\n")
	if st.CiscoClientCompat {
		b.WriteString("cisco-client-compat = true\n")
	}
	if st.Dtls {
		b.WriteString("dtls-legacy = true\n")
	}
	b.WriteString("use-occtl = true\n")
	fmt.Fprintf(&b, "pid-file = %s\n", rt.PidPath)
	b.WriteString("max-clients = 0\n")
	b.WriteString("max-same-clients = 0\n")
	b.WriteString("keepalive = 32400\n")
	if st.Dpd > 0 {
		fmt.Fprintf(&b, "dpd = %d\n", st.Dpd)
	}
	if st.MobileDpd > 0 {
		fmt.Fprintf(&b, "mobile-dpd = %d\n", st.MobileDpd)
	}
	if st.IdleTimeout > 0 {
		fmt.Fprintf(&b, "idle-timeout = %d\n", st.IdleTimeout)
	}
	// Short session-resume window (Ovira lesson): a user cut for quota or
	// expiry must not be able to keep resuming a cached session cookie.
	b.WriteString("session-control = true\n")
	fmt.Fprintf(&b, "cookie-timeout = %d\n", st.CookieTimeout)
	b.WriteString("auth-timeout = 240\n")
	b.WriteString("config-per-user = " + rt.PerUserDir + "\n")
	b.WriteString("connect-script = " + rt.ConnectScript + "\n")
	b.WriteString("disconnect-script = " + rt.DiscScript + "\n")
	if secret := strings.TrimSpace(st.CamouflageSecret); secret != "" {
		b.WriteString("enable-camouflage = true\n")
		b.WriteString("camouflage-secret = \"" + secret + "\"\n")
		b.WriteString("camouflage-realm = \"Restricted Content\"\n")
	}
	return b.String()
}

// --- inbound registry helpers ----------------------------------------------

// allOcInbounds lists the OpenConnect inbounds (empty when the registry is
// unavailable, e.g. in unit tests without the migration).
func (s *OpenConnectService) allOcInbounds() []model.VpnInbound {
	inbounds, err := NewVpnInboundService().ListInbounds(model.VpnInboundKindOpenConnect)
	if err != nil {
		return nil
	}
	return inbounds
}

// allOcRuntimes resolves every OpenConnect inbound to its runtime layout,
// falling back to the default runtime when the registry has none.
func (s *OpenConnectService) allOcRuntimes() []ocRuntime {
	inbounds := s.allOcInbounds()
	if len(inbounds) == 0 {
		return []ocRuntime{ocDefaultRuntime()}
	}
	rts := make([]ocRuntime, 0, len(inbounds))
	for i := range inbounds {
		rts = append(rts, ocInboundRuntime(&inbounds[i]))
	}
	return rts
}

// entitledOcRuntimes resolves the inbounds a user may use to runtimes.
func (s *OpenConnectService) entitledOcRuntimes(user *model.OpenConnectUser) []ocRuntime {
	inbounds := s.allOcInbounds()
	if len(inbounds) == 0 {
		return []ocRuntime{ocDefaultRuntime()}
	}
	var rts []ocRuntime
	for i := range inbounds {
		if UserEntitledTo(user.InboundIds, &inbounds[i], inbounds) {
			rts = append(rts, ocInboundRuntime(&inbounds[i]))
		}
	}
	if len(rts) == 0 {
		rts = append(rts, ocDefaultRuntime())
	}
	return rts
}

// parseInboundIdsInput accepts the client-form entitlement encodings: a
// JSON array ("[1,2]"), a comma list ("1,2") or a single id ("3").
func parseInboundIdsInput(s string) []int {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, "[") {
		return model.ParseInboundIds(s)
	}
	var ids []int
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && n > 0 {
			ids = append(ids, n)
		}
	}
	return ids
}

// normalizeInboundIdsInput canonicalises a client-form entitlement value
// for storage ("" = default inbound only).
func normalizeInboundIdsInput(s string) string {
	return model.FormatInboundIds(parseInboundIdsInput(s))
}

// ConnectHostPort resolves the public endpoint of one inbound for the
// subscription layer: an attached Host override wins; otherwise the
// inbound's own remote host, else the module-level remote host, else the
// server's detected public IP; the port is the host's port when set,
// else the inbound's public remote port, else the module's remote port.
func (s *OpenConnectService) ConnectHostPort(ib *model.VpnInbound) (string, string) {
	st := loadOpenConnectSettings()
	host := ""
	port := 0
	if ib != nil {
		host = strings.TrimSpace(ib.RemoteHost)
		port = ib.PublicRemotePort()
	}
	if host == "" {
		host = st.remoteHost()
	}
	if port <= 0 {
		port = st.RemotePort
	}
	if addr, hostPort, _, ok := VpnInboundHostOverride(ib); ok {
		host = addr
		if hostPort > 0 {
			port = hostPort
		}
	}
	return host, strconv.Itoa(port)
}

// --- certificates ------------------------------------------------------------

// CertPinFor returns the SHA-1 pin of one inbound's certificate, or "" when
// no certificate exists yet.
func (s *OpenConnectService) CertPinFor(rt ocRuntime) string {
	data, err := os.ReadFile(rt.CertPath)
	if err != nil {
		return ""
	}
	pin, err := CertPinSHA1(data)
	if err != nil {
		return ""
	}
	return pin
}

// ensureOcInboundCert generates a self-signed certificate for one inbound
// when its cert/key pair is missing (same openssl flow as the legacy
// module-level ensureCertificate).
func (s *OpenConnectService) ensureOcInboundCert(rt ocRuntime) error {
	if _, err := os.Stat(rt.CertPath); err == nil {
		if _, err := os.Stat(rt.KeyPath); err == nil {
			return nil
		}
	}
	host, _ := s.ConnectHostPort(rt.Inbound)
	if host == "" {
		host = detectServerIP()
	}
	san := "DNS:" + host
	if isIP := strings.Count(host, ".") == 3 && strings.Trim(host, "0123456789.") == ""; isIP {
		san = "IP:" + host
	}
	if err := os.MkdirAll(rt.Dir, 0755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	script := fmt.Sprintf(`
openssl req -new -x509 -days 3650 -nodes -newkey rsa:2048 \
  -keyout %s -out %s -subj "/CN=%s" \
  -addext "subjectAltName=%s" >/dev/null 2>&1
chmod 600 %s
`, rt.KeyPath, rt.CertPath, host, san, rt.KeyPath)
	_, err := execModuleBash(ctx, script)
	return err
}

// --- ocpasswd / per-user sync per inbound ------------------------------------

// ocPerUserConfigContent renders one config-per-user file: the concurrent
// session cap plus, when a speed limit is set, ocserv's rx/tx data rates
// (bits/s; the stored SpeedLimit is kbit/s). Pure function — unit tested.
func ocPerUserConfigContent(limitIP int, speedLimit int) string {
	var b strings.Builder
	if limitIP > 0 {
		fmt.Fprintf(&b, "max-same-clients = %d\n", limitIP)
	}
	if speedLimit > 0 {
		rate := speedLimit * 1000
		fmt.Fprintf(&b, "rx-data-rate = %d\n", rate)
		fmt.Fprintf(&b, "tx-data-rate = %d\n", rate)
	}
	return b.String()
}

// syncPerUserConfigFor writes (or removes) one user's config-per-user file
// on one inbound. A failed write is returned: the file carries the user's
// session/speed limits, so dropping the error would leave ocserv running
// without limits the panel believes are applied.
func (s *OpenConnectService) syncPerUserConfigFor(rt ocRuntime, name string, limitIP int, speedLimit int) error {
	if !validClientNameRegexp.MatchString(name) {
		return nil
	}
	path := filepath.Join(rt.PerUserDir, name)
	content := ocPerUserConfigContent(limitIP, speedLimit)
	if content == "" {
		_ = os.Remove(path)
		return nil
	}
	if err := os.MkdirAll(rt.PerUserDir, 0755); err != nil {
		return err
	}
	return writeModuleConfigFile(path, []byte(content), 0644)
}

// syncClientEntitlement fans one user out across the inbounds: entitled
// inbounds get the ocpasswd entry, lock state and per-user config;
// non-entitled inbounds get any stale entry removed. Failures on the
// grant side (password, lock state, per-user config) are returned — the
// first one wins — because the user otherwise cannot authenticate (or
// stays unlocked) while the panel reports success. Removal-side failures
// stay best-effort: deleting an entry that may not exist is idempotent
// cleanup, and ocpasswd errors on absent users.
func (s *OpenConnectService) syncClientEntitlement(user *model.OpenConnectUser) error {
	entitled := map[string]bool{}
	for _, rt := range s.entitledOcRuntimes(user) {
		entitled[rt.PasswdPath] = true
	}
	blocked := !user.Enable || user.CombinedBlock
	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, rt := range s.allOcRuntimes() {
		if entitled[rt.PasswdPath] {
			if user.Password != "" {
				note(s.ocpasswdSetFor(rt, user.Name, user.Password))
			}
			note(s.ocpasswdSetLockedFor(rt, user.Name, blocked))
			note(s.syncPerUserConfigFor(rt, user.Name, user.LimitIP, user.SpeedLimit))
		} else {
			_ = s.ocpasswdDeleteFor(rt, user.Name)
			s.ocpasswdForgetLockFor(rt, user.Name)
			_ = os.Remove(filepath.Join(rt.PerUserDir, user.Name))
		}
	}
	return firstErr
}

// syncOcpasswdFor rewrites one inbound's ocpasswd membership from the DB:
// only users entitled to that inbound are written (with their lock state);
// stale entries of non-entitled users are removed.
func (s *OpenConnectService) syncOcpasswdFor(rt ocRuntime) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var users []model.OpenConnectUser
	if err := db.Find(&users).Error; err != nil {
		return err
	}
	inbounds := s.allOcInbounds()
	var firstErr error
	for _, u := range users {
		entitled := len(inbounds) == 0 || (rt.Inbound != nil && UserEntitledTo(u.InboundIds, rt.Inbound, inbounds))
		if !entitled && rt.IsDefault && len(inbounds) == 0 {
			entitled = true
		}
		if entitled {
			if u.Password != "" {
				if err := s.ocpasswdSetFor(rt, u.Name, u.Password); err != nil && firstErr == nil {
					firstErr = err
				}
			}
			if err := s.ocpasswdSetLockedFor(rt, u.Name, !u.Enable || u.CombinedBlock); err != nil && firstErr == nil {
				firstErr = err
			}
			if err := s.syncPerUserConfigFor(rt, u.Name, u.LimitIP, u.SpeedLimit); err != nil && firstErr == nil {
				firstErr = err
			}
		} else {
			_ = s.ocpasswdDeleteFor(rt, u.Name)
			_ = os.Remove(filepath.Join(rt.PerUserDir, u.Name))
		}
	}
	return firstErr
}

// --- occtl per inbound ---------------------------------------------------------

func occtlArgs(rt ocRuntime, args ...string) []string {
	return append([]string{"--socket-file", rt.ControlPath}, args...)
}

// QueryLiveSessionsFor returns the sessions one inbound's occtl reports.
func (s *OpenConnectService) QueryLiveSessionsFor(rt ocRuntime) ([]OpenConnectLiveSession, error) {
	// 5(b): when ocserv is down (or never installed) its control
	// socket does not exist, and querying it every 10 s only spams
	// "occtl show users: ... No such file or directory" into the
	// journal. An absent socket means the daemon cannot have live
	// sessions, so skip quietly instead of erroring. (On Turkey the
	// default runtime's socket /var/run/occtl.socket is absent
	// while ocserv is stopped, with no OC inbounds at all.)
	if _, err := os.Stat(rt.ControlPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []OpenConnectLiveSession{}, nil
		}
		return nil, fmt.Errorf("check occtl socket: %w", err)
	}
	// Leave a full poll budget for direct execution if the systemd-run
	// probe hangs and needs its entire timeout.
	ctx, cancel := context.WithTimeout(context.Background(), systemdRunProbeTimeout+5*time.Second)
	defer cancel()
	out, err := execModulePrivileged(ctx, "occtl", occtlArgs(rt, "--json", "show", "users")...)
	if err != nil {
		return nil, fmt.Errorf("occtl show users: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if strings.TrimSpace(string(out)) == "" {
		return nil, errors.New("empty occtl response")
	}
	return ParseOcctlUsers(out)
}

// occtlRunFor executes one occtl command against one inbound (best effort).
func (s *OpenConnectService) occtlRunFor(rt ocRuntime, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := execModulePrivileged(ctx, "occtl", occtlArgs(rt, args...)...)
	if err != nil {
		return fmt.Errorf("occtl %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// --- inbound lifecycle ---------------------------------------------------------

const ocTemplateUnitContent = `[Unit]
Description=NOVA OpenConnect (ocserv) instance %i
After=network.target

[Service]
ExecStart=/usr/sbin/ocserv -f -c /etc/ocserv/instances/%i/ocserv.conf
Restart=on-failure

[Install]
WantedBy=multi-user.target
`

// ensureOcTemplateUnit writes the shared systemd template unit when missing.
func ensureOcTemplateUnit() error {
	if _, err := os.Stat(ocTemplateUnitPath); err == nil {
		return nil
	}
	return os.WriteFile(ocTemplateUnitPath, []byte(ocTemplateUnitContent), 0644)
}

// writeOcInboundScripts renders the connect/disconnect hooks of one
// non-default inbound (the disconnect hook drops spool records into the
// inbound's own spool dir).
func (s *OpenConnectService) writeOcInboundScripts(rt ocRuntime) error {
	if err := os.MkdirAll(ocservBinDir, 0755); err != nil {
		return err
	}
	connectScript := "#!/bin/sh\n# NOVA X Panel: ocserv connect hook (no-op placeholder for parity with the disconnect hook).\nexit 0\n"
	if err := os.WriteFile(rt.ConnectScript, []byte(connectScript), 0755); err != nil {
		return err
	}
	discScript := fmt.Sprintf(`#!/bin/sh
# NOVA X Panel: ocserv disconnect hook. See openconnect.go for the contract.
[ -n "$USERNAME" ] || exit 0
mkdir -p %[1]s
f="%[1]s/disc-$(date +%%s)-$$.json"
printf '{"user":"%%s","virtual_ip":"%%s","bytes_in":%%s,"bytes_out":%%s,"duration":%%s,"at":%%s}' \
  "$USERNAME" "$IP_REMOTE" "${STATS_BYTES_IN:-0}" "${STATS_BYTES_OUT:-0}" "${STATS_DURATION:-0}" "$(date +%%s)" \
  > "$f.tmp" && mv "$f.tmp" "$f"
exit 0
`, rt.SpoolDir)
	return os.WriteFile(rt.DiscScript, []byte(discScript), 0755)
}

// SyncOpenConnectInbound (re)materialises one inbound: config, certificate,
// ocpasswd + per-user sync, NAT and the running unit.
func (s *OpenConnectService) SyncOpenConnectInbound(ib *model.VpnInbound) error {
	if ib == nil {
		return errors.New("inbound is nil")
	}
	s.lock.Lock()
	defer s.lock.Unlock()

	rt := ocInboundRuntime(ib)
	if rt.IsDefault {
		if err := s.writeConfigAndScripts(); err != nil {
			return err
		}
		if err := s.syncOcpasswdFor(rt); err != nil {
			return err
		}
		subnet := ib.Subnet
		if subnet == "" {
			subnet = loadOpenConnectSettings().Subnet
		}
		ensureModuleNAT(subnet)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := execModulePrivileged(ctx, "systemctl", "restart", rt.UnitName)
		return err
	}

	if err := os.MkdirAll(rt.Dir, 0755); err != nil {
		return err
	}
	if err := os.MkdirAll(rt.PerUserDir, 0755); err != nil {
		return err
	}
	if err := os.MkdirAll(rt.SpoolDir, 0755); err != nil {
		return err
	}
	if _, err := os.Stat(rt.PasswdPath); os.IsNotExist(err) {
		if f, err := os.OpenFile(rt.PasswdPath, os.O_CREATE, 0600); err == nil {
			_ = f.Close()
		}
	}
	if err := s.ensureOcInboundCert(rt); err != nil {
		return fmt.Errorf("failed to prepare ocserv certificate: %w", err)
	}
	if err := ensureOcTemplateUnit(); err != nil {
		return err
	}
	if err := s.writeOcInboundScripts(rt); err != nil {
		return err
	}
	conf := RenderOcservConfigFor(rt, ib, parseOcInboundSettings(ib))
	if err := os.WriteFile(rt.ConfPath, []byte(conf), 0644); err != nil {
		return err
	}
	if err := s.syncOcpasswdFor(rt); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = execModulePrivileged(ctx, "systemctl", "daemon-reload")
	if _, err := execModulePrivileged(ctx, "systemctl", "enable", "--now", rt.UnitName); err != nil {
		return fmt.Errorf("start %s: %w", rt.UnitName, err)
	}
	if ib.Subnet != "" {
		ensureModuleNAT(ib.Subnet)
	}
	return nil
}

// TeardownOpenConnectDefault stops and disables the shared main ocserv
// unit. It is the delete completion for the DEFAULT inbound when no
// successor exists to assume the main layout: with no OpenConnect
// inbound left in the registry, the daemon must not keep serving the
// deleted inbound's rendered config and ocpasswd. The layout files are
// left in place — creating a new default inbound re-renders every one
// of them via SyncOpenConnectInbound.
func (s *OpenConnectService) TeardownOpenConnectDefault() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := execModulePrivileged(ctx, "systemctl", "disable", "--now", ocservUnitName)
	return err
}

// RemoveOpenConnectInbound tears down one non-default inbound's runtime:
// unit stopped + disabled, instance dir and spool dir removed.
func (s *OpenConnectService) RemoveOpenConnectInbound(ib *model.VpnInbound) error {
	if ib == nil {
		return errors.New("inbound is nil")
	}
	rt := ocInboundRuntime(ib)
	if rt.IsDefault {
		return errors.New("the default OpenConnect inbound cannot be removed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, _ = execModulePrivileged(ctx, "systemctl", "disable", "--now", rt.UnitName)
	_ = os.RemoveAll(rt.Dir)
	_ = os.RemoveAll(rt.SpoolDir)
	_ = os.Remove(rt.ConnectScript)
	_ = os.Remove(rt.DiscScript)
	return nil
}

// --- status --------------------------------------------------------------------

// OpenConnectClientInfoExt is the status client row: the shared
// VPNClientInfo shape plus the multi-inbound entitlement and speed limit.
type OpenConnectClientInfoExt struct {
	VPNClientInfo
	InboundIds []int `json:"inboundIds"`
	SpeedLimit int   `json:"speedLimit"`
}

// OpenConnectInboundStatus is one row of the status payload's inbounds array.
type OpenConnectInboundStatus struct {
	Id         int    `json:"id"`
	Name       string `json:"name"`
	Remark     string `json:"remark"`
	Port       int    `json:"port"`
	RemotePort int    `json:"remotePort"`
	Enable     bool   `json:"enable"`
	IsDefault  bool   `json:"isDefault"`
	CertPin    string `json:"certPin"`
	Online     int    `json:"online"`
}

// openConnectInboundStatuses builds the per-inbound status array. The
// default inbound's online count reuses already-fetched sessions when
// provided; other inbounds are counted from their own occtl (failures
// tolerated as 0).
func (s *OpenConnectService) openConnectInboundStatuses(defaultSessions []OpenConnectLiveSession) []OpenConnectInboundStatus {
	inbounds := s.allOcInbounds()
	out := []OpenConnectInboundStatus{}
	for i := range inbounds {
		ib := &inbounds[i]
		rt := ocInboundRuntime(ib)
		online := 0
		var sessions []OpenConnectLiveSession
		if rt.IsDefault && defaultSessions != nil {
			sessions = defaultSessions
		} else if live, err := s.QueryLiveSessionsFor(rt); err == nil {
			sessions = live
		}
		seen := map[string]bool{}
		for _, sess := range sessions {
			seen[strings.ToLower(sess.Name)] = true
		}
		online = len(seen)
		out = append(out, OpenConnectInboundStatus{
			Id:         ib.Id,
			Name:       ib.Name,
			Remark:     ib.Remark,
			Port:       ib.Port,
			RemotePort: ib.PublicRemotePort(),
			Enable:     ib.Enable,
			IsDefault:  ib.IsDefault,
			CertPin:    s.CertPinFor(rt),
			Online:     online,
		})
	}
	return out
}

// GetStatusForInbound returns the status payload scoped to one inbound
// (resolved by id, name or "" for the default). The default inbound keeps
// the exact legacy GetStatus behaviour.
func (s *OpenConnectService) GetStatusForInbound(ref string, scopes ...OpenConnectAccessScope) (*OpenConnectStatus, error) {
	ib, err := NewVpnInboundService().ResolveInboundByRef(model.VpnInboundKindOpenConnect, ref)
	if err != nil || ib == nil || ib.IsDefault {
		return s.GetStatus(scopes...)
	}
	scope := OpenConnectAccessScope{Mode: 2, IsOwner: true}
	if len(scopes) > 0 {
		scope = scopes[0]
	}
	rt := ocInboundRuntime(ib)
	ist := parseOcInboundSettings(ib)
	host, portStr := s.ConnectHostPort(ib)
	remotePort, _ := strconv.Atoi(portStr)

	status := &OpenConnectStatus{
		Installed:        s.isInstalled(),
		Port:             ib.Port,
		UdpPort:          ist.UdpPort,
		Proto:            "tcp+udp",
		Subnet:           ib.Subnet,
		DirectIP:         detectServerIP(),
		RemoteHost:       host,
		RemotePort:       remotePort,
		CertPin:          s.CertPinFor(rt),
		Camouflage:       ist.CamouflageSecret != "",
		ConnectedClients: []OpenConnectConnectedClient{},
		Clients:          []OpenConnectClientInfoExt{},
		AdminStats:       []OpenVPNAdminUsage{},
	}
	if status.Subnet == "" {
		status.Subnet = loadOpenConnectSettings().Subnet
	}
	if status.Installed {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		out, err := execModulePrivileged(ctx, "systemctl", "is-active", rt.UnitName)
		cancel()
		status.Running = err == nil && strings.TrimSpace(string(out)) == "active"
	}

	liveSessions, _ := s.QueryLiveSessionsFor(rt)
	onlineIPs := map[string][]string{}
	connectedByName := map[string][]OpenConnectLiveSession{}
	for _, sess := range liveSessions {
		key := strings.ToLower(sess.Name)
		addr := sess.RealAddress
		if addr == "" {
			addr = sess.VirtualIp
		}
		if addr != "" {
			onlineIPs[key] = append(onlineIPs[key], addr)
		}
		connectedByName[key] = append(connectedByName[key], sess)
		status.ConnectedClients = append(status.ConnectedClients, OpenConnectConnectedClient{
			CommonName:     sess.Name,
			RealAddress:    sess.RealAddress,
			BytesReceived:  FormatBytes(sess.BytesReceived),
			BytesSent:      FormatBytes(sess.BytesSent),
			ConnectedSince: strconv.FormatInt(sess.ConnectedAt, 10),
		})
	}
	status.OnlineClients = len(connectedByName)
	status.Inbounds = s.openConnectInboundStatuses(nil)

	db := database.GetDB()
	if db == nil {
		return status, nil
	}
	var users []model.OpenConnectUser
	q := db.Model(&model.OpenConnectUser{})
	if scope.Mode == 1 && !scope.IsOwner {
		q = q.Where("owner_admin_id = ?", scope.AdminID)
	} else if scope.Mode == 0 && !scope.IsOwner {
		q = q.Where("1 = 0")
	}
	if err := q.Order("id ASC").Find(&users).Error; err != nil {
		return status, err
	}
	inbounds := s.allOcInbounds()
	adminNames := adminUsernamesById()
	ovpnSvc := NewOpenVPNService()
	nowMs := time.Now().UnixMilli()
	adminAgg := map[int]*OpenVPNAdminUsage{}
	for _, u := range users {
		if !UserEntitledTo(u.InboundIds, ib, inbounds) {
			continue
		}
		status.TotalUp += u.Up
		status.TotalDown += u.Down
		info := moduleClientInfo(u.Name, u.Password, u.Enable, u.TotalGB, u.ExpiryTime, u.LimitIP,
			u.Up, u.Down, u.CreatedAt, u.OwnerAdminId, adminNames[u.OwnerAdminId], u.SubId,
			ovpnSvc.BuildClientSubUrl(u.SubId), onlineIPs, nowMs)
		ext := OpenConnectClientInfoExt{VPNClientInfo: info, InboundIds: model.ParseInboundIds(u.InboundIds), SpeedLimit: u.SpeedLimit}
		if ext.InboundIds == nil {
			ext.InboundIds = []int{}
		}
		if sess, ok := connectedByName[strings.ToLower(u.Name)]; ok && len(sess) > 0 && sess[0].ConnectedAt > 0 {
			ext.Since = time.Unix(sess[0].ConnectedAt, 0).Format("2006-01-02 15:04:05")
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
		if _, online := connectedByName[strings.ToLower(u.Name)]; online {
			agg.OnlineCount++
		}
	}
	status.TotalClients = len(status.Clients)
	status.TotalUsed = status.TotalUp + status.TotalDown
	status.TotalUsedStr = FormatBytes(status.TotalUsed)
	status.TotalUpStr = FormatBytes(status.TotalUp)
	status.TotalDownStr = FormatBytes(status.TotalDown)
	adminIds := make([]int, 0, len(adminAgg))
	for id := range adminAgg {
		adminIds = append(adminIds, id)
	}
	for i := 0; i < len(adminIds); i++ {
		for j := i + 1; j < len(adminIds); j++ {
			if adminIds[j] < adminIds[i] {
				adminIds[i], adminIds[j] = adminIds[j], adminIds[i]
			}
		}
	}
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
