package service

import (
	"context"
	"crypto/sha1"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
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

// OpenConnect (Cisco AnyConnect) module — a sibling of the OpenVPN module
// built on the stock ocserv daemon, following the same shape:
//
//   - the panel installs and owns the daemon config (/etc/ocserv/ocserv.conf),
//   - users live in model.OpenConnectUser rows keyed by SubId,
//   - credentials are synced to /etc/ocserv/ocpasswd by driving the ocpasswd
//     tool (the file only ever contains crypt(3) hashes),
//   - live sessions and per-session byte counters come from
//     `occtl --json show users`,
//   - ocserv's disconnect-script drops a spool record with the session's
//     final STATS_BYTES_IN/OUT so the accounting job can finalize a session
//     exactly instead of losing the tail since the last poll,
//   - a periodic job folds deltas into the DB and enforces quota / expiry /
//     disabled state with `occtl terminate` + `ocpasswd -l`.
//
// Direction convention (same as OpenVPN): Up = bytes client -> server,
// Down = bytes server -> client. occtl reports RX/TX from the server's point
// of view, so RX maps to Up and TX maps to Down.

const (
	ocservDir           = "/etc/ocserv"
	ocservConfPath      = "/etc/ocserv/ocserv.conf"
	ocservPasswdPath    = "/etc/ocserv/ocpasswd"
	ocservPerUserDir    = "/etc/ocserv/config-per-user"
	ocservCertPath      = "/etc/ocserv/server-cert.pem"
	ocservKeyPath       = "/etc/ocserv/server-key.pem"
	ocservUnitName      = "ocserv.service"
	ocservSpoolDir      = "/var/lib/x-ui/ocserv-spool"
	ocservBinDir        = "/usr/local/x-ui/bin"
	ocservConnectScript = "/usr/local/x-ui/bin/ocserv-connect.sh"
	ocservDiscScript    = "/usr/local/x-ui/bin/ocserv-disconnect.sh"

	defaultOCSubnet = "10.11.0.0/24"
	defaultOCPort   = 443
)

// Path overrides used by tests (same pattern as the OpenVPN module's
// ccdDirOverride).
var (
	ocservConfPathOverride   string
	ocservPasswdPathOverride string
	ocservPerUserOverride    string
	ocservSpoolDirOverride   string
	ocservCertPathOverride   string
)

func getOcservConfPath() string {
	if ocservConfPathOverride != "" {
		return ocservConfPathOverride
	}
	return ocservConfPath
}

func getOcservPasswdPath() string {
	if ocservPasswdPathOverride != "" {
		return ocservPasswdPathOverride
	}
	return ocservPasswdPath
}

func getOcservPerUserDir() string {
	if ocservPerUserOverride != "" {
		return ocservPerUserOverride
	}
	return ocservPerUserDir
}

func getOcservSpoolDir() string {
	if ocservSpoolDirOverride != "" {
		return ocservSpoolDirOverride
	}
	return ocservSpoolDir
}

func getOcservCertPath() string {
	if ocservCertPathOverride != "" {
		return ocservCertPathOverride
	}
	return ocservCertPath
}

var ocservTrafficMu sync.Mutex

// desired ocpasswd lock state cache, so the enforcement job does not shell
// out to ocpasswd for every user on every cycle. Package-level because
// service instances are created per controller/job.
var (
	ocLockMu    sync.Mutex
	ocLockState = map[string]bool{}
)

// OpenConnectSettings is the module's persisted configuration.
type OpenConnectSettings struct {
	RemoteHost       string `json:"remote_host"`
	RemotePort       int    `json:"remote_port"` // public port shown to users (defaults to TCPPort)
	TCPPort          int    `json:"tcp_port"`
	UDPPort          int    `json:"udp_port"`
	Subnet           string `json:"subnet"`
	CamouflageSecret string `json:"camouflage_secret"`
}

func loadOpenConnectSettings() OpenConnectSettings {
	tcpPort, _ := strconv.Atoi(moduleSettingGet("openconnect_tcp_port", strconv.Itoa(defaultOCPort)))
	if tcpPort <= 0 || tcpPort > 65535 {
		tcpPort = defaultOCPort
	}
	udpPort, _ := strconv.Atoi(moduleSettingGet("openconnect_udp_port", strconv.Itoa(tcpPort)))
	if udpPort <= 0 || udpPort > 65535 {
		udpPort = tcpPort
	}
	remotePort, _ := strconv.Atoi(moduleSettingGet("openconnect_remote_port", "0"))
	if remotePort <= 0 || remotePort > 65535 {
		remotePort = tcpPort
	}
	subnet := moduleSettingGet("openconnect_subnet", defaultOCSubnet)
	if subnet == "" {
		subnet = defaultOCSubnet
	}
	return OpenConnectSettings{
		RemoteHost:       moduleSettingGet("openconnect_remote_host", ""),
		RemotePort:       remotePort,
		TCPPort:          tcpPort,
		UDPPort:          udpPort,
		Subnet:           subnet,
		CamouflageSecret: moduleSettingGet("openconnect_camouflage_secret", ""),
	}
}

// remoteHost resolves the address users connect to: the configured remote
// host, else the server's detected public IP (same fallback as OpenVPN).
func (st OpenConnectSettings) remoteHost() string {
	if h := strings.TrimSpace(st.RemoteHost); h != "" {
		return h
	}
	return detectServerIP()
}

// OpenConnectSubEndpoint returns the public endpoint + certificate pin the
// subscription page shows for the AnyConnect block. A Host attached to
// the default OpenConnect inbound overrides the module-level endpoint,
// exactly as it does for the per-server profile (ConnectHostPort).
func OpenConnectSubEndpoint() (host string, port int, certPin string) {
	st := loadOpenConnectSettings()
	svc := NewOpenConnectService()
	host, port = st.remoteHost(), st.RemotePort
	if def, err := NewVpnInboundService().DefaultInbound(model.VpnInboundKindOpenConnect); err == nil && def != nil {
		// fixed12: resolve through the same chain as the per-inbound
		// profile (ConnectHostPort): Host override -> inbound
		// remoteHost -> module remote host -> server IP. The legacy
		// code skipped the inbound remoteHost step.
		h, p := svc.ConnectHostPort(def)
		host = h
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			port = n
		}
	}
	return host, port, svc.CertPin()
}

// OpenConnectLiveSession is one session parsed from `occtl --json show users`.
type OpenConnectLiveSession struct {
	Name          string
	SessionId     string
	RealAddress   string
	VirtualIp     string
	BytesReceived int64 // client -> server (user upload)
	BytesSent     int64 // server -> client (user download)
	ConnectedAt   int64 // unix seconds, 0 when occtl does not report it
}

// normalizeOcctlKey lower-cases a JSON key and strips non-alphanumerics so
// the parser tolerates occtl's spelling drift across versions
// ("Bytes RX", "bytes_rx", "RX" all collapse to the same lookup).
func normalizeOcctlKey(k string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(k) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func occtlField(m map[string]any, names ...string) (any, bool) {
	for k, v := range m {
		// occtl emits raw RX/TX byte counters and _RX/_TX display strings
		// together. The normalized names collide; never treat the display
		// strings as byte counters. Other underscore fields (e.g. the
		// connection timestamp) still fall through.
		if strings.EqualFold(k, "_RX") || strings.EqualFold(k, "_TX") {
			continue
		}
		nk := normalizeOcctlKey(k)
		for _, n := range names {
			if nk == n {
				return v, true
			}
		}
	}
	return nil, false
}

func occtlString(m map[string]any, names ...string) string {
	if v, ok := occtlField(m, names...); ok {
		switch t := v.(type) {
		case string:
			return strings.TrimSpace(t)
		case float64:
			return strconv.FormatInt(int64(t), 10)
		}
	}
	return ""
}

func occtlInt(m map[string]any, names ...string) int64 {
	if v, ok := occtlField(m, names...); ok {
		switch t := v.(type) {
		case float64:
			return int64(t)
		case string:
			n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
			return n
		}
	}
	return 0
}

// ParseOcctlUsers parses `occtl --json show users` output. occtl versions
// differ in key spelling and in whether counters are strings or numbers, and
// some wrap the array in an object; all of those shapes are accepted.
// Sessions without a username are dropped.
func ParseOcctlUsers(data []byte) ([]OpenConnectLiveSession, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return []OpenConnectLiveSession{}, nil
	}
	var rawList []map[string]any
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &rawList); err != nil {
			return nil, fmt.Errorf("parse occtl users json: %w", err)
		}
	} else {
		var wrapper map[string]any
		if err := json.Unmarshal([]byte(trimmed), &wrapper); err != nil {
			return nil, fmt.Errorf("parse occtl users json: %w", err)
		}
		found := false
		for k, v := range wrapper {
			if normalizeOcctlKey(k) == "users" {
				if arr, ok := v.([]any); ok {
					for _, item := range arr {
						if m, ok := item.(map[string]any); ok {
							rawList = append(rawList, m)
						} else {
							return nil, errors.New("invalid occtl user entry")
						}
					}
					found = true
				}
			}
		}
		if !found {
			// A single bare session object.
			rawList = []map[string]any{wrapper}
		}
	}

	sessions := make([]OpenConnectLiveSession, 0, len(rawList))
	for _, m := range rawList {
		name := occtlString(m, "username", "user", "name")
		if name == "" {
			return nil, errors.New("missing occtl username")
		}
		rx, rxErr := strconv.ParseInt(occtlString(m, "rx", "bytesrx", "bytesin", "inbytes", "received"), 10, 64)
		tx, txErr := strconv.ParseInt(occtlString(m, "tx", "bytestx", "bytesout", "outbytes", "sent"), 10, 64)
		if rxErr != nil || txErr != nil || rx < 0 || tx < 0 {
			return nil, errors.New("incomplete occtl counters")
		}
		sessions = append(sessions, OpenConnectLiveSession{
			Name:          name,
			SessionId:     occtlString(m, "id", "sessionid"),
			RealAddress:   occtlString(m, "remoteip", "realip", "fromip"),
			VirtualIp:     occtlString(m, "localip", "vpnip", "ipv4", "ip"),
			BytesReceived: rx,
			BytesSent:     tx,
			ConnectedAt:   occtlInt(m, "connectedat", "connectedsince", "since"),
		})
	}
	return sessions, nil
}

// RenderOcservConfig renders the panel-owned ocserv.conf for the given
// settings. It is a thin wrapper over RenderOcservConfigFor for the default
// inbound (legacy layout, DTLS + Cisco compat on, dpd 90 / mobile-dpd 1800,
// cookie-timeout 300), so its output is unchanged. Pure function — unit
// tested.
func RenderOcservConfig(st OpenConnectSettings) string {
	ib := &model.VpnInbound{
		Kind:      model.VpnInboundKindOpenConnect,
		Name:      "default",
		IsDefault: true,
		Port:      st.TCPPort,
		Subnet:    st.Subnet,
	}
	return RenderOcservConfigFor(ocInboundRuntime(ib), ib, OcInboundSettings{
		UdpPort:           st.UDPPort,
		Dtls:              true,
		CiscoClientCompat: true,
		CamouflageSecret:  st.CamouflageSecret,
		Dpd:               90,
		MobileDpd:         1800,
		CookieTimeout:     300,
	})
}

// CertPinSHA1 computes the SHA-1 fingerprint (colon-separated upper-case hex)
// of the first certificate in a PEM bundle — the pin AnyConnect shows and
// the subscription page displays for comparison. Pure function.
func CertPinSHA1(pemBytes []byte) (string, error) {
	for {
		var block *pem.Block
		block, pemBytes = pem.Decode(pemBytes)
		if block == nil {
			return "", errors.New("no certificate found in PEM data")
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return "", fmt.Errorf("parse certificate: %w", err)
		}
		sum := sha1.Sum(block.Bytes)
		parts := make([]string, len(sum))
		for i, v := range sum {
			parts[i] = fmt.Sprintf("%02X", v)
		}
		return strings.Join(parts, ":"), nil
	}
}

// OpenConnectStatus mirrors OpenVPNStatus's JSON shape for the module page.
type OpenConnectStatus struct {
	Installed        bool                         `json:"installed"`
	Running          bool                         `json:"running"`
	Port             int                          `json:"port"`
	UdpPort          int                          `json:"udp_port"`
	Proto            string                       `json:"proto"`
	Subnet           string                       `json:"subnet"`
	DirectIP         string                       `json:"direct_ip"`
	RemoteHost       string                       `json:"remote_host"`
	RemotePort       int                          `json:"remote_port"`
	CertPin          string                       `json:"cert_pin"`
	Camouflage       bool                         `json:"camouflage"`
	TotalClients     int                          `json:"total_clients"`
	OnlineClients    int                          `json:"online_clients"`
	TotalUp          int64                        `json:"total_up"`
	TotalDown        int64                        `json:"total_down"`
	TotalUsed        int64                        `json:"total_used"`
	TotalUsedStr     string                       `json:"total_used_str"`
	TotalUpStr       string                       `json:"total_up_str"`
	TotalDownStr     string                       `json:"total_down_str"`
	ConnectedClients []OpenConnectConnectedClient `json:"connected_clients"`
	Clients          []OpenConnectClientInfoExt   `json:"clients"`
	AdminStats       []OpenVPNAdminUsage          `json:"admin_stats"`
	Inbounds         []OpenConnectInboundStatus   `json:"inbounds"`
}

// OpenConnectService manages the ocserv daemon, its users and accounting.
type OpenConnectService struct {
	lock sync.Mutex
}

func NewOpenConnectService() *OpenConnectService {
	return &OpenConnectService{}
}

// CertPin returns the SHA-1 pin of the default inbound's ocserv
// certificate, or "" when no certificate exists yet.
func (s *OpenConnectService) CertPin() string {
	return s.CertPinFor(ocDefaultRuntime())
}

func (s *OpenConnectService) isInstalled() bool {
	if _, err := exec.LookPath("ocserv"); err == nil {
		return true
	}
	if _, err := os.Stat("/usr/sbin/ocserv"); err == nil {
		return true
	}
	_, err := os.Stat(getOcservConfPath())
	return err == nil
}

func (s *OpenConnectService) isRunning() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := execModulePrivileged(ctx, "systemctl", "is-active", ocservUnitName)
	if err == nil && strings.TrimSpace(string(out)) == "active" {
		return true
	}
	// Fall back to occtl: if it answers, the daemon is up.
	_, err = s.QueryLiveSessions()
	return err == nil
}

// QueryLiveSessions returns the sessions the default inbound's occtl
// currently reports.
func (s *OpenConnectService) QueryLiveSessions() ([]OpenConnectLiveSession, error) {
	return s.QueryLiveSessionsFor(ocDefaultRuntime())
}

// occtlRun executes one occtl command against the default inbound.
func (s *OpenConnectService) occtlRun(args ...string) error {
	return s.occtlRunFor(ocDefaultRuntime(), args...)
}

// ocpasswdSetFor creates or updates one user's entry in one inbound's
// ocpasswd file (hashed by the ocpasswd tool itself; the panel never writes
// the file directly).
//
// Rewriting an entry resets its on-disk lock marker (the ocpasswd tool
// stores a fresh hash without the lock prefix), so a successful rewrite
// invalidates the cached lock state for the entry: the next
// ocpasswdSetLockedFor must re-apply the DB's desired state instead of
// trusting the cache. Without this, any entitlement resync or settings
// save silently unlocked users the panel believed were locked.
func (s *OpenConnectService) ocpasswdSetFor(rt ocRuntime, name, password string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stdin := password + "\n" + password + "\n"
	out, err := execModulePrivilegedStdin(ctx, stdin, "ocpasswd", "-c", rt.PasswdPath, name)
	if err != nil {
		return fmt.Errorf("ocpasswd set %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	s.ocpasswdForgetLockFor(rt, name)
	return nil
}

// ocpasswdSet is ocpasswdSetFor for the default inbound.
func (s *OpenConnectService) ocpasswdSet(name, password string) error {
	return s.ocpasswdSetFor(ocDefaultRuntime(), name, password)
}

func (s *OpenConnectService) ocpasswdDeleteFor(rt ocRuntime, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := execModulePrivileged(ctx, "ocpasswd", "-c", rt.PasswdPath, "-d", name)
	if err != nil {
		return fmt.Errorf("ocpasswd delete %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	// A deleted entry has no lock state; drop the cached value so a
	// later re-creation is locked/unlocked from the DB truth.
	s.ocpasswdForgetLockFor(rt, name)
	return nil
}

func (s *OpenConnectService) ocpasswdDelete(name string) error {
	return s.ocpasswdDeleteFor(ocDefaultRuntime(), name)
}

// ocpasswdSetLockedFor locks or unlocks a user in one inbound's ocpasswd,
// skipping the shell-out when the cached desired state already matches.
// The cache is keyed by passwd file so inbounds do not mask each other.
// The cache only ever describes the file's current state because
// ocpasswdSetFor and ocpasswdDeleteFor invalidate the entry whenever
// they rewrite or remove it (a rewrite clears the on-disk lock marker).
// A failed lock/unlock is returned to the caller: the cache is only
// updated on success, so the next sync retries — but the failure itself
// must not be hidden, because a user who should be locked out would
// otherwise keep authenticating.
func (s *OpenConnectService) ocpasswdSetLockedFor(rt ocRuntime, name string, locked bool) error {
	key := rt.PasswdPath + "|" + name
	ocLockMu.Lock()
	if cur, ok := ocLockState[key]; ok && cur == locked {
		ocLockMu.Unlock()
		return nil
	}
	ocLockMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	flag := "-u"
	if locked {
		flag = "-l"
	}
	out, err := execModulePrivileged(ctx, "ocpasswd", "-c", rt.PasswdPath, flag, name)
	if err != nil {
		return fmt.Errorf("ocpasswd lock state %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	ocLockMu.Lock()
	ocLockState[key] = locked
	ocLockMu.Unlock()
	return nil
}

func (s *OpenConnectService) ocpasswdSetLocked(name string, locked bool) error {
	return s.ocpasswdSetLockedFor(ocDefaultRuntime(), name, locked)
}

func (s *OpenConnectService) ocpasswdForgetLockFor(rt ocRuntime, name string) {
	ocLockMu.Lock()
	delete(ocLockState, rt.PasswdPath+"|"+name)
	ocLockMu.Unlock()
}

func (s *OpenConnectService) ocpasswdForgetLock(name string) {
	s.ocpasswdForgetLockFor(ocDefaultRuntime(), name)
}

// syncPerUserConfig writes (or removes) the default inbound's
// config-per-user file carrying the user's concurrent-session cap. ocserv
// re-reads these at connect time.
func (s *OpenConnectService) syncPerUserConfig(name string, limitIP int) {
	s.syncPerUserConfigFor(ocDefaultRuntime(), name, limitIP, 0)
}

// KillClient terminates every live session of the user on every inbound
// and invalidates the session cookies, so a cut user cannot silently
// resume (occtl terminate, not disconnect).
func (s *OpenConnectService) KillClient(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	var firstErr error
	for _, rt := range s.allOcRuntimes() {
		if err := s.occtlRunFor(rt, "terminate", "user", name); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// CanManageClient enforces the caller's scope against one client row.
func (s *OpenConnectService) CanManageClient(scope OpenConnectAccessScope, name string) error {
	db := database.GetDB()
	owner := -1
	if db != nil {
		var user model.OpenConnectUser
		if err := db.Where("name = ?", name).First(&user).Error; err == nil {
			owner = user.OwnerAdminId
		}
	}
	return canManageModuleClient(scope, name, owner, "OpenConnect")
}

func (s *OpenConnectService) GetStatus(scopes ...OpenConnectAccessScope) (*OpenConnectStatus, error) {
	s.lock.Lock()
	defer s.lock.Unlock()

	scope := OpenConnectAccessScope{Mode: 2, IsOwner: true}
	if len(scopes) > 0 {
		scope = scopes[0]
	}
	st := loadOpenConnectSettings()

	status := &OpenConnectStatus{
		Installed:        s.isInstalled(),
		Port:             st.TCPPort,
		UdpPort:          st.UDPPort,
		Proto:            "tcp+udp",
		Subnet:           st.Subnet,
		DirectIP:         detectServerIP(),
		RemoteHost:       st.RemoteHost,
		RemotePort:       st.RemotePort,
		CertPin:          s.CertPin(),
		Camouflage:       st.CamouflageSecret != "",
		ConnectedClients: []OpenConnectConnectedClient{},
		Clients:          []OpenConnectClientInfoExt{},
		AdminStats:       []OpenVPNAdminUsage{},
		Inbounds:         []OpenConnectInboundStatus{},
	}
	if status.Installed {
		status.Running = s.isRunning()
	}

	liveSessions, _ := s.QueryLiveSessions()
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

	status.Inbounds = s.openConnectInboundStatuses(liveSessions)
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

// AddClient creates the ocpasswd entry and the DB row for a new user.
func (s *OpenConnectService) AddClient(name string, password string, totalGB int64, expiryTime int64, limitIP int, ownerAdminId ...int) error {
	return s.addClientInternal(name, password, totalGB, expiryTime, limitIP, "", "", "", 0, ownerAdminId...)
}

// AddClientWithInbounds is AddClient with an explicit inbound entitlement
// (JSON array string or comma list; empty = default inbound) and a
// per-user speed limit in kbit/s.
func (s *OpenConnectService) AddClientWithInbounds(name string, password string, totalGB int64, expiryTime int64, limitIP int, inboundIds string, speedLimit int, ownerAdminId ...int) error {
	return s.addClientInternal(name, password, totalGB, expiryTime, limitIP, "", "", normalizeInboundIdsInput(inboundIds), speedLimit, ownerAdminId...)
}

// AddClientWithSub creates (or refreshes) the user bound to a subscription
// identity — the shape the panel's client service uses for combined accounts.
func (s *OpenConnectService) AddClientWithSub(name string, password string, totalGB int64, expiryTime int64, limitIP int, subId string, email string, ownerAdminId ...int) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var existing model.OpenConnectUser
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
		return EnqueueModuleClientSync(model.VpnInboundKindOpenConnect, existing.Name, false)
	}
	return s.addClientInternal(name, password, totalGB, expiryTime, limitIP, subId, email, "", 0, ownerAdminId...)
}

// AddClientWithSubInbounds creates a fresh user bound to a subscription
// identity with an explicit inbound entitlement — the shape unified
// customer creation uses, where the caller has already verified that the
// name and the SubId are unused (so no refresh-upsert semantics apply).
func (s *OpenConnectService) AddClientWithSubInbounds(name string, password string, totalGB int64, expiryTime int64, limitIP int, subId string, email string, inboundIds string, speedLimit int, ownerAdminId ...int) error {
	return s.addClientInternal(name, password, totalGB, expiryTime, limitIP, subId, email, normalizeInboundIdsInput(inboundIds), speedLimit, ownerAdminId...)
}

func (s *OpenConnectService) addClientInternal(name string, password string, totalGB int64, expiryTime int64, limitIP int, subId string, email string, inboundIds string, speedLimit int, ownerAdminId ...int) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	password = strings.TrimSpace(password)
	if !validClientNameRegexp.MatchString(name) {
		name = SanitizeOpenVPNClientName(name, subId)
	}
	if name == "server" {
		return fmt.Errorf("client name 'server' is reserved")
	}
	if password == "" {
		password = RandomOpenVPNSubId()
	}

	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var count int64
	db.Model(&model.OpenConnectUser{}).Where("name = ?", name).Count(&count)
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

	user := &model.OpenConnectUser{
		Name:         name,
		Password:     password,
		Enable:       true,
		TotalGB:      totalGB,
		ExpiryTime:   expiryTime,
		LimitIP:      limitIP,
		OwnerAdminId: uOwner,
		SubId:        subId,
		Email:        email,
		InboundIds:   inboundIds,
		SpeedLimit:   speedLimit,
	}
	if user.SubId == "" {
		user.SubId = RandomOpenVPNSubId()
	}
	// fixed12: the DB row commits FIRST and the ocpasswd materialisation
	// moves to the durable client-sync queue. The old ordering ran
	// ocpasswd inline before the insert, so on a host with dead dbus
	// the create burned the whole exec deadline and rolled back.
	if err := createLinkedVPNUser(db, user, subId); err != nil {
		return fmt.Errorf("failed to save client to database: %w", err)
	}
	// Fresh user: baseline the entitled set at zero.
	initVpnUserBaselines(vpnBaselineUserOpenConnect, "", user.Name, user.InboundIds)
	return EnqueueModuleClientSync(model.VpnInboundKindOpenConnect, user.Name, false)
}

// UpdateClient updates limits/password/enable state and re-syncs ocserv.
// The client's inbound entitlement and speed limit are left untouched.
func (s *OpenConnectService) UpdateClient(name string, password string, totalGB int64, expiryTime int64, limitIP int, enable bool) error {
	return s.updateClientInternal(name, password, totalGB, expiryTime, limitIP, enable, nil, nil)
}

// UpdateClientWithInbounds is UpdateClient plus entitlement / speed-limit
// editing. An empty inboundIds value keeps the stored entitlement;
// otherwise it is normalised (JSON array string or comma list) and stored.
func (s *OpenConnectService) UpdateClientWithInbounds(name string, password string, totalGB int64, expiryTime int64, limitIP int, enable bool, inboundIds string, speedLimit int) error {
	var ids *string
	if strings.TrimSpace(inboundIds) != "" {
		normalized := normalizeInboundIdsInput(inboundIds)
		ids = &normalized
	}
	return s.updateClientInternal(name, password, totalGB, expiryTime, limitIP, enable, ids, &speedLimit)
}

func (s *OpenConnectService) updateClientInternal(name string, password string, totalGB int64, expiryTime int64, limitIP int, enable bool, inboundIds *string, speedLimit *int) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.OpenConnectUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}
	oldStored := user.InboundIds

	if password != "" && password != user.Password {
		user.Password = password
	}
	user.TotalGB = totalGB
	user.ExpiryTime = expiryTime
	user.LimitIP = limitIP
	user.Enable = enable
	if inboundIds != nil {
		user.InboundIds = *inboundIds
	}
	if speedLimit != nil {
		user.SpeedLimit = *speedLimit
	}
	if err := db.Save(&user).Error; err != nil {
		return err
	}
	if inboundIds != nil {
		// Keep the row-traffic baselines in step with the entitlement
		// change (gains baseline at current counters, losses drop).
		syncVpnUserBaselines(vpnBaselineUserOpenConnect, "", user.Name,
			oldStored, user.InboundIds, user.Up, user.Down)
	}

	// fixed12: the entitlement re-sync (ocpasswd + lock state +
	// per-user config) and the disable path's session kill move to
	// the durable client-sync queue; the request only commits the row.
	return EnqueueModuleClientSync(model.VpnInboundKindOpenConnect, user.Name, !enable)
}

// ResetClientTraffic zeroes the user's counters and session bookkeeping.
func (s *OpenConnectService) ResetClientTraffic(name string) error {
	name = strings.TrimSpace(name)
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.OpenConnectUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}
	if err := db.Model(&user).Updates(map[string]any{"up": 0, "down": 0}).Error; err != nil {
		return err
	}
	_ = db.Where("name = ?", name).Delete(&model.OpenConnectSession{}).Error
	return nil
}

// DeleteClient removes the ocpasswd entry, per-user config, sessions and row.
func (s *OpenConnectService) DeleteClient(name string) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var user model.OpenConnectUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}
	// fixed12: row + session bookkeeping go inline (cheap, and the row
	// disappearing first is the anti-resurrection guarantee); the
	// ocpasswd removal, per-user cleanup and session kill are the
	// queued task's job.
	_ = db.Where("name = ?", name).Delete(&model.OpenConnectSession{}).Error
	if err := db.Delete(&user).Error; err != nil {
		return err
	}
	return EnqueueModuleClientSync(model.VpnInboundKindOpenConnect, name, true)
}

// FindUserBySubIdOrEmail resolves a subscription identity to the OC user.
func (s *OpenConnectService) FindUserBySubIdOrEmail(id string) (*model.OpenConnectUser, error) {
	var user model.OpenConnectUser
	db := database.GetDB()
	if err := db.Where("sub_id = ?", id).First(&user).Error; err == nil && user.Id > 0 {
		return &user, nil
	}
	if err := db.Where("name = ? OR email = ?", id, id).First(&user).Error; err == nil && user.Id > 0 {
		return &user, nil
	}
	return nil, errors.New("openconnect user not found")
}

// ApplyLiveSessionDeltas folds occtl session counters into user totals and
// maintains open_connect_sessions. Sessions that vanished from occtl output
// are marked Ended (their final totals arrive via the disconnect spool).
func (s *OpenConnectService) ApplyLiveSessionDeltas(liveSessions []OpenConnectLiveSession) error {
	return s.applyLiveSessionDeltas(liveSessions, true)
}

func (s *OpenConnectService) applyLiveSessionDeltas(liveSessions []OpenConnectLiveSession, completeSnapshot bool) error {
	ocservTrafficMu.Lock()
	defer ocservTrafficMu.Unlock()
	return commitOcSnapshot(liveSessions, completeSnapshot)
}
func commitOcSnapshot(liveSessions []OpenConnectLiveSession, completeSnapshot bool) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}

	// Never advance a session baseline without committing the corresponding
	// client traffic, otherwise a failed write permanently loses that delta.
	return db.Transaction(func(tx *gorm.DB) error {
		return persistOpenConnectLiveDeltas(tx, liveSessions, completeSnapshot)
	})
}

func persistOpenConnectLiveDeltas(db *gorm.DB, liveSessions []OpenConnectLiveSession, completeSnapshot bool) error {
	var existing []model.OpenConnectSession
	if err := db.Where("ended = ?", false).Find(&existing).Error; err != nil {
		return err
	}
	byKey := make(map[string]*model.OpenConnectSession, len(existing))
	for i := range existing {
		sess := &existing[i]
		byKey[ocSessionKey(sess.Name, sess.SessionId, sess.VirtualIp)] = sess
	}

	activeKeys := map[string]bool{}
	nowMs := time.Now().UnixMilli()
	type delta struct{ up, down int64 }
	userDeltas := map[string]*delta{}

	for _, sess := range liveSessions {
		name := strings.TrimSpace(sess.Name)
		if name == "" {
			continue
		}
		key := ocSessionKey(name, sess.SessionId, sess.VirtualIp)
		activeKeys[key] = true

		var dRx, dTx int64
		if prior := byKey[key]; prior != nil && sess.ConnectedAt > 0 && prior.ConnectedAt/1000 != sess.ConnectedAt {
			if err := db.Model(prior).Updates(map[string]any{"ended": true, "ended_at": nowMs}).Error; err != nil {
				return err
			}
			delete(byKey, key)
		}
		if row, found := byKey[key]; found {
			dRx = counterDelta(row.LastRx, sess.BytesReceived)
			dTx = counterDelta(row.LastTx, sess.BytesSent)
			row.LastRx = sess.BytesReceived
			row.LastTx = sess.BytesSent
			row.RealIp = sess.RealAddress
			row.UpdatedAt = nowMs
			if err := db.Model(row).Updates(map[string]any{
				"last_rx": sess.BytesReceived, "last_tx": sess.BytesSent,
				"real_ip": sess.RealAddress, "updated_at": nowMs,
			}).Error; err != nil {
				return err
			}
		} else {
			// First sighting: the session's counters so far belong to this
			// session (occtl counters start at 0 per session).
			dRx = sess.BytesReceived
			dTx = sess.BytesSent
			connectedAt := sess.ConnectedAt * 1000
			if connectedAt <= 0 {
				connectedAt = nowMs
			}
			row := &model.OpenConnectSession{
				Name:        name,
				SessionId:   sess.SessionId,
				RealIp:      sess.RealAddress,
				VirtualIp:   sess.VirtualIp,
				LastRx:      sess.BytesReceived,
				LastTx:      sess.BytesSent,
				ConnectedAt: connectedAt,
				UpdatedAt:   nowMs,
			}
			if err := db.Create(row).Error; err != nil {
				return err
			}
			byKey[key] = row
		}
		if dRx > 0 || dTx > 0 {
			d, ok := userDeltas[name]
			if !ok {
				d = &delta{}
				userDeltas[name] = d
			}
			d.up += dRx
			d.down += dTx
		}
	}

	// A failed inbound poll is not a disconnect. Keep its missing rows
	// live until a complete snapshot or final spool record can settle them.
	// Ending them here would count the old bytes again on the next poll.
	if completeSnapshot {
		for key, row := range byKey {
			if !activeKeys[key] && !row.Ended {
				if err := db.Model(row).Updates(map[string]any{"ended": true, "ended_at": nowMs}).Error; err != nil {
					return err
				}
			}
		}
	}

	for name, d := range userDeltas {
		if err := addVPNBytes(db, &model.OpenConnectUser{}, name, d.up, d.down); err != nil {
			return err
		}
	}
	return nil
}

func ocSessionKey(name, sessionId, virtualIp string) string {
	id := sessionId
	if id == "" {
		id = virtualIp
	}
	return strings.ToLower(name) + "|" + id
}

// counterDelta returns cur-last, treating a counter reset (cur < last) as a
// fresh session counter (the whole current value is new traffic).
func counterDelta(last, cur int64) int64 {
	if cur >= last {
		return cur - last
	}
	return cur
}

// ocservDisconnectRecord is one spool file written by the disconnect script.
type ocservDisconnectRecord struct {
	VirtualIP string `json:"virtual_ip"`
	User      string `json:"user"`
	BytesIn   int64  `json:"bytes_in"`  // client -> server (up)
	BytesOut  int64  `json:"bytes_out"` // server -> client (down)
	Duration  int64  `json:"duration"`
	At        int64  `json:"at"` // unix seconds
}

// parseOcservDisconnectRecord parses one spool file's JSON content.
func parseOcservDisconnectRecord(data []byte) (*ocservDisconnectRecord, error) {
	var rec ocservDisconnectRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	if rec.User == "" {
		return nil, errors.New("disconnect record without user")
	}
	return &rec, nil
}

// processDisconnectSpool drains the default inbound's disconnect spool.
func (s *OpenConnectService) processDisconnectSpool() {
	s.processDisconnectSpoolFor(ocDefaultRuntime())
}

// processDisconnectSpoolFor drains one inbound's disconnect-script records:
// for each, the oldest Ended session row of that user is finalized with the
// remainder (final total - already counted) and deleted.
func (s *OpenConnectService) processDisconnectSpoolFor(rt ocRuntime) {
	dir := rt.SpoolDir
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	db := database.GetDB()
	if db == nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		rec, err := parseOcservDisconnectRecord(data)
		if err != nil {
			_ = os.Remove(path) // malformed record: drop it, never retry forever
			continue
		}
		err = commitVPNFinal(db, path, data, func(tx *gorm.DB) error {
			var candidates []model.OpenConnectSession
			query := tx.Where("LOWER(name) = ?", strings.ToLower(rec.User))
			if rec.VirtualIP != "" {
				query = query.Where("virtual_ip = ? OR virtual_ip = ''", rec.VirtualIP)
			}
			if err := query.Order("ended DESC, ended_at ASC, id ASC").Find(&candidates).Error; err != nil {
				return err
			}
			var row model.OpenConnectSession
			for _, candidate := range candidates {
				scope, _, named := strings.Cut(candidate.SessionId, "|")
				if named && (rt.IsDefault || scope != rt.Name) || !named && !rt.IsDefault {
					continue
				}
				if rec.At > 0 && candidate.ConnectedAt/1000 > rec.At {
					continue
				}
				if row.Id != 0 && row.Ended == candidate.Ended {
					return errors.New("ambiguous OpenConnect final session")
				}
				if row.Id == 0 {
					row = candidate
				}
			}
			if err := addVPNBytes(tx, &model.OpenConnectUser{}, rec.User, max(0, rec.BytesIn-row.LastRx), max(0, rec.BytesOut-row.LastTx)); err != nil {
				return err
			}
			if row.Id != 0 {
				return tx.Delete(&row).Error
			}
			return nil
		})
		if err != nil {
			logger.Errorf("openconnect: final accounting failed: %v", err)
		}
	}

	// Drop ended rows whose spool record never arrived (script disabled or
	// daemon killed) after 24h — the tail since the last poll is lost, the
	// same window the OpenVPN module accepts on daemon restart.
	cutoff := time.Now().Add(-24 * time.Hour).UnixMilli()
	_ = db.Where("ended = ? AND ended_at > 0 AND ended_at < ?", true, cutoff).
		Delete(&model.OpenConnectSession{}).Error
}

// SyncTraffic polls every inbound's occtl, folds deltas, and finalizes
// ended sessions from every inbound's disconnect spool.
func (s *OpenConnectService) SyncTraffic() error {
	ocservTrafficMu.Lock()
	defer ocservTrafficMu.Unlock()
	rts := s.allOcRuntimes()
	var sessions []OpenConnectLiveSession
	var firstErr error
	for _, rt := range rts {
		s.processDisconnectSpoolFor(rt)
		live, err := s.QueryLiveSessionsFor(rt)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !rt.IsDefault {
			for i := range live {
				id := live[i].SessionId
				if id == "" {
					id = live[i].VirtualIp
				}
				live[i].SessionId = rt.Name + "|" + id
			}
		}
		sessions = append(sessions, live...)
	}
	if len(rts) == 1 && firstErr != nil {
		return firstErr
	}
	return errors.Join(firstErr, commitOcSnapshot(sessions, firstErr == nil))
}

// SyncTrafficAndEnforceLimits is the module job body: accounting + quota /
// expiry / disabled / combined-block enforcement + per-user session caps.
func (s *OpenConnectService) SyncTrafficAndEnforceLimits() {
	if err := s.SyncTraffic(); err != nil {
		logger.Errorf("openconnect: traffic sync failed: %v", err)
	}

	db := database.GetDB()
	if db == nil {
		return
	}
	var users []model.OpenConnectUser
	if err := db.Find(&users).Error; err != nil {
		return
	}
	type rtSession struct {
		rt   ocRuntime
		sess OpenConnectLiveSession
	}
	liveByName := map[string][]rtSession{}
	for _, rt := range s.allOcRuntimes() {
		liveSessions, _ := s.QueryLiveSessionsFor(rt)
		for _, sess := range liveSessions {
			key := strings.ToLower(sess.Name)
			liveByName[key] = append(liveByName[key], rtSession{rt: rt, sess: sess})
		}
	}

	nowMs := time.Now().UnixMilli()
	for _, u := range users {
		totalUsed := u.Up + u.Down
		isExpired := u.ExpiryTime > 0 && nowMs >= u.ExpiryTime
		isExceeded := u.TotalGB > 0 && totalUsed >= u.TotalGB*1024*1024*1024
		blocked := !u.Enable || isExpired || isExceeded || u.CombinedBlock
		for _, rt := range s.entitledOcRuntimes(&u) {
			if err := s.ocpasswdSetLockedFor(rt, u.Name, blocked); err != nil {
				// Job context: the log is the surface. The lock cache
				// only updates on success, so the next cycle retries.
				logger.Errorf("openconnect: enforce lock state for %s: %v", u.Name, err)
			}
		}
		sessions := liveByName[strings.ToLower(u.Name)]
		if blocked {
			if len(sessions) > 0 {
				_ = s.KillClient(u.Name)
			}
			continue
		}
		// Per-user concurrent session cap (config-per-user also enforces it
		// at connect time; this sweep covers config edits mid-session).
		if u.LimitIP > 0 && len(sessions) > u.LimitIP {
			for _, extra := range sessions[u.LimitIP:] {
				if extra.sess.SessionId != "" {
					_ = s.occtlRunFor(extra.rt, "disconnect", "id", extra.sess.SessionId)
				}
			}
		}
	}
}

// writeConfigAndScripts renders ocserv.conf and the connect/disconnect hook
// scripts from current settings.
func (s *OpenConnectService) writeConfigAndScripts() error {
	st := loadOpenConnectSettings()
	if err := os.MkdirAll(ocservDir, 0755); err != nil {
		return err
	}
	if err := os.MkdirAll(getOcservPerUserDir(), 0755); err != nil {
		return err
	}
	if err := os.MkdirAll(getOcservSpoolDir(), 0755); err != nil {
		return err
	}
	if err := os.MkdirAll(ocservBinDir, 0755); err != nil {
		return err
	}
	if err := os.WriteFile(getOcservConfPath(), []byte(RenderOcservConfig(st)), 0644); err != nil {
		return err
	}
	connectScript := "#!/bin/sh\n# NOVA X Panel: ocserv connect hook (no-op placeholder for parity with the disconnect hook).\nexit 0\n"
	// Usernames are restricted to [a-zA-Z0-9_-] by panel validation, so the
	// JSON below needs no escaping.
	discScript := fmt.Sprintf(`#!/bin/sh
# NOVA X Panel: ocserv disconnect hook. ocserv exports STATS_BYTES_IN (client
# -> server), STATS_BYTES_OUT (server -> client) and STATS_DURATION for the
# finished session; drop one JSON record per disconnect for the panel's
# accounting job to finalize the session exactly.
[ -n "$USERNAME" ] || exit 0
mkdir -p %[1]s
f="%[1]s/disc-$(date +%%s)-$$.json"
printf '{"user":"%%s","virtual_ip":"%%s","bytes_in":%%s,"bytes_out":%%s,"duration":%%s,"at":%%s}' \
  "$USERNAME" "$IP_REMOTE" "${STATS_BYTES_IN:-0}" "${STATS_BYTES_OUT:-0}" "${STATS_DURATION:-0}" "$(date +%%s)" \
  > "$f.tmp" && mv "$f.tmp" "$f"
exit 0
`, getOcservSpoolDir())
	if err := os.WriteFile(ocservConnectScript, []byte(connectScript), 0755); err != nil {
		return err
	}
	return os.WriteFile(ocservDiscScript, []byte(discScript), 0755)
}

// ensureCertificate generates the default inbound's self-signed server
// certificate when none is configured (clients then rely on the SHA-1 pin
// shown on the sub page; a real certificate can replace these files at any
// time).
func (s *OpenConnectService) ensureCertificate() error {
	return s.ensureOcInboundCert(ocDefaultRuntime())
}

// SaveSettings persists module settings, rewrites the daemon config and
// restarts ocserv when it is installed.
func (s *OpenConnectService) SaveSettings(remoteHost string, remotePort int, tcpPort int, udpPort int, subnet string, camouflageSecret string) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	if tcpPort > 0 && tcpPort <= 65535 {
		if inUse, reason := isPortInUseByInbounds(tcpPort); inUse {
			return errors.New(reason)
		}
		if err := moduleSettingSet("openconnect_tcp_port", strconv.Itoa(tcpPort)); err != nil {
			return fmt.Errorf("save TCP port: %w", err)
		}
	}
	if udpPort > 0 && udpPort <= 65535 {
		if err := moduleSettingSet("openconnect_udp_port", strconv.Itoa(udpPort)); err != nil {
			return fmt.Errorf("save UDP port: %w", err)
		}
	}
	if remotePort > 0 && remotePort <= 65535 {
		if err := moduleSettingSet("openconnect_remote_port", strconv.Itoa(remotePort)); err != nil {
			return fmt.Errorf("save remote port: %w", err)
		}
	}
	if err := moduleSettingSet("openconnect_remote_host", strings.TrimSpace(remoteHost)); err != nil {
		return fmt.Errorf("save remote host: %w", err)
	}
	if subnet = strings.TrimSpace(subnet); subnet != "" {
		if err := moduleSettingSet("openconnect_subnet", subnet); err != nil {
			return fmt.Errorf("save subnet: %w", err)
		}
	}
	if err := moduleSettingSet("openconnect_camouflage_secret", strings.TrimSpace(camouflageSecret)); err != nil {
		return fmt.Errorf("save camouflage secret: %w", err)
	}

	if s.isInstalled() {
		if err := s.writeConfigAndScripts(); err != nil {
			return err
		}
		ensureModuleNAT(loadOpenConnectSettings().Subnet)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = execModulePrivileged(ctx, "systemctl", "restart", ocservUnitName)
	}
	return nil
}

// RestartService rewrites the config and restarts ocserv.
func (s *OpenConnectService) RestartService() error {
	s.lock.Lock()
	defer s.lock.Unlock()

	if err := s.writeConfigAndScripts(); err != nil {
		return err
	}
	ensureModuleNAT(loadOpenConnectSettings().Subnet)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := execModulePrivileged(ctx, "systemctl", "restart", ocservUnitName); err != nil {
		diagOut, _ := execModuleBash(ctx, "journalctl -u ocserv -n 12 --no-pager 2>&1")
		return fmt.Errorf("restart failed: %v\nDiagnostic logs:\n%s", err, strings.TrimSpace(string(diagOut)))
	}
	return nil
}

// AutoInstallOpenConnect installs ocserv, writes config + hooks + cert,
// syncs every DB user into ocpasswd, sets up NAT and starts the service.
func (s *OpenConnectService) AutoInstallOpenConnect(port int) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	if port > 0 && port <= 65535 {
		if inUse, reason := isPortInUseByInbounds(port); inUse {
			return errors.New(reason)
		}
		if err := moduleSettingSet("openconnect_tcp_port", strconv.Itoa(port)); err != nil {
			return fmt.Errorf("save TCP port: %w", err)
		}
		if err := moduleSettingSet("openconnect_udp_port", strconv.Itoa(port)); err != nil {
			return fmt.Errorf("save UDP port: %w", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	script := `
export DEBIAN_FRONTEND=noninteractive
if ! command -v ocserv >/dev/null 2>&1 || ! command -v occtl >/dev/null 2>&1 || ! command -v ocpasswd >/dev/null 2>&1; then
    if command -v apt-get >/dev/null 2>&1; then
        apt-get update -y || true
        apt-get install -y ocserv openssl iptables || true
    elif command -v dnf >/dev/null 2>&1; then
        dnf install -y ocserv openssl iptables || true
    elif command -v yum >/dev/null 2>&1; then
        yum install -y ocserv openssl iptables || true
    elif command -v pacman >/dev/null 2>&1; then
        pacman -Sy --noconfirm ocserv openssl iptables || true
    fi
fi
mkdir -p /etc/ocserv /var/run
[ -f /etc/ocserv/ocpasswd ] || touch /etc/ocserv/ocpasswd
chmod 600 /etc/ocserv/ocpasswd
sysctl -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || true
`
	if _, err := execModuleBash(ctx, script); err != nil {
		return fmt.Errorf("auto-install failed: %w", err)
	}
	if err := s.ensureCertificate(); err != nil {
		return fmt.Errorf("failed to prepare ocserv certificate: %w", err)
	}
	if err := s.writeConfigAndScripts(); err != nil {
		return err
	}

	// Sync every existing DB user into ocpasswd (self-healing after reinstall).
	var syncErr error
	db := database.GetDB()
	if db != nil {
		var users []model.OpenConnectUser
		_ = db.Find(&users).Error
		for i := range users {
			if err := s.syncClientEntitlement(&users[i]); err != nil && syncErr == nil {
				syncErr = err
			}
		}
	}

	ensureModuleNAT(loadOpenConnectSettings().Subnet)

	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel2()
	_, _ = execModulePrivileged(ctx2, "systemctl", "enable", ocservUnitName)
	if _, err := execModulePrivileged(ctx2, "systemctl", "restart", ocservUnitName); err != nil {
		diagOut, _ := execModuleBash(ctx2, "journalctl -u ocserv -n 12 --no-pager 2>&1")
		return fmt.Errorf("ocserv start failed: %v\nDiagnostic logs:\n%s", err, strings.TrimSpace(string(diagOut)))
	}
	if syncErr != nil {
		return fmt.Errorf("installed, but syncing existing users into ocpasswd failed: %w", syncErr)
	}
	return nil
}

// GetLog returns recent ocserv journal records.
func (s *OpenConnectService) GetLog() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := execModuleBash(ctx, "journalctl -u ocserv -n 100 --no-pager 2>/dev/null")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// OpenConnectSettingsForPanel exposes the settings to the controller layer.
func (s *OpenConnectService) Settings() OpenConnectSettings {
	return loadOpenConnectSettings()
}
