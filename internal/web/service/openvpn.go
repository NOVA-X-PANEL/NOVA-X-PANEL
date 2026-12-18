package service

import (
	"bufio"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
)

const (
	defaultCcdDir   = "/etc/openvpn/ccd"
	openvpnUnitName = "openvpn-server@server.service"
	mgmtAddress     = "127.0.0.1:7505"
)

// The OpenVPN filesystem layout. These are vars (not consts) so tests
// can point the service at a synthetic stack tree; production always
// uses the defaults below.
var (
	defaultEasyRsaDir = "/etc/openvpn/easy-rsa"
	defaultServerDir  = "/etc/openvpn/server"
	defaultServerConf = "/etc/openvpn/server/server.conf"
)

var (
	validClientNameRegexp = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)
	openvpnTrafficMu      sync.Mutex
	ccdDirOverride        string
	mgmtAddressOverride   string
)

func getMgmtAddress() string {
	if mgmtAddressOverride != "" {
		return mgmtAddressOverride
	}
	return mgmtAddress
}

// RandomOpenVPNSubId generates a cryptographically secure 16-character hex string for OpenVPN subscriptions.
func RandomOpenVPNSubId() string {
	b := make([]byte, 8)
	if _, err := crand.Read(b); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func getCcdDir() string {
	if ccdDirOverride != "" {
		return ccdDirOverride
	}
	return defaultCcdDir
}

func ensureCcdDir() error {
	return os.MkdirAll(getCcdDir(), 0755)
}

func setClientBlocked(name string, blocked bool) error {
	name = strings.TrimSpace(name)
	if !validClientNameRegexp.MatchString(name) || name == "server" {
		return fmt.Errorf("invalid client name")
	}
	// Multi-inbound path: update the CCD entry of every inbound the user
	// is entitled to (and clear stale entries elsewhere). The two
	// OpenVPN scopes may hold DIFFERENT users under the same name: each
	// row is synced against its own scope's inbounds only.
	if db := database.GetDB(); db != nil {
		var users []model.OpenVPNUser
		svc := &OpenVPNService{}
		if err := db.Where("name = ?", name).Find(&users).Error; err == nil && len(users) > 0 {
			handled := false
			var firstErr error
			for i := range users {
				if inbounds := svc.listOpenVPNInboundsScoped(users[i].EffectiveScope()); len(inbounds) > 0 {
					handled = true
					if err := svc.syncCCDForUser(&users[i], inbounds, blocked); err != nil && firstErr == nil {
						firstErr = err
					}
				}
			}
			if handled {
				return firstErr
			}
		}
	}
	if err := ensureCcdDir(); err != nil {
		return err
	}
	ccdPath := filepath.Join(getCcdDir(), name)
	if blocked {
		return os.WriteFile(ccdPath, []byte("disable\n"), 0644)
	}
	_ = os.Remove(ccdPath)
	return nil
}

// setClientBlockedForUser is setClientBlocked for a caller that holds
// the exact user row (the unified cascade paths): only that row's scope
// is synced, so a same-named user on the other surface is untouched.
func setClientBlockedForUser(user *model.OpenVPNUser, blocked bool) error {
	if user == nil {
		return fmt.Errorf("invalid client name")
	}
	if db := database.GetDB(); db != nil {
		svc := &OpenVPNService{}
		if inbounds := svc.listOpenVPNInboundsScoped(user.EffectiveScope()); len(inbounds) > 0 {
			return svc.syncCCDForUser(user, inbounds, blocked)
		}
	}
	return setClientBlocked(user.Name, blocked)
}

// OpenVPNLiveSession represents an active session parsed from OpenVPN management socket.
type OpenVPNLiveSession struct {
	CommonName     string
	RealAddress    string
	VirtualAddress string
	BytesReceived  int64
	BytesSent      int64
	ConnectedSince string
}

// OpenVPNConnectedClient represents an active connection shown in UI.
type OpenVPNConnectedClient struct {
	CommonName     string `json:"common_name"`
	RealAddress    string `json:"real_address"`
	BytesReceived  string `json:"bytes_received"`
	BytesSent      string `json:"bytes_sent"`
	ConnectedSince string `json:"connected_since"`
}

// OpenVPNClientInfo represents an issued client certificate with limits and live usage.
type OpenVPNClientInfo struct {
	Name               string   `json:"name"`
	Password           string   `json:"password"`
	Enable             bool     `json:"enable"`
	TotalGB            int64    `json:"total_gb"`
	ExpiryTime         int64    `json:"expiry_time"`
	LimitIP            int      `json:"limit_ip"`
	Up                 int64    `json:"up"`
	Down               int64    `json:"down"`
	TotalUsed          int64    `json:"total_used"`
	TrafficUsedStr     string   `json:"traffic_used_str"`
	TrafficLimitStr    string   `json:"traffic_limit_str"`
	TrafficPercent     float64  `json:"traffic_percent"`
	CreatedAt          string   `json:"created_at"`
	IsConnected        bool     `json:"is_connected"`
	ConnectedIPs       []string `json:"connected_ips"`
	CurrentConnections int      `json:"current_connections"`
	Since              string   `json:"since,omitempty"`
	IsExpired          bool     `json:"is_expired"`
	IsTrafficExceeded  bool     `json:"is_traffic_exceeded"`
	OwnerAdminId       int      `json:"owner_admin_id"`
	OwnerAdminUsername string   `json:"owner_admin_username"`
	SubId              string   `json:"sub_id"`
	SubUrl             string   `json:"sub_url"`
	// InboundIds is the stored entitlement (JSON id list, "" = default
	// inbound only); StaticIp is the optional pinned tunnel address.
	// Additive fields for the multi-inbound UI — existing fields are
	// untouched so the shop bot's parsing keeps working.
	InboundIds string `json:"inboundIds"`
	StaticIp   string `json:"staticIp"`
}

// OpenVPNAccessScope defines the permission boundary for the acting admin.
type OpenVPNAccessScope struct {
	AdminID int
	Mode    int // 0 = None, 1 = Own, 2 = All
	IsOwner bool
}

// OpenVPNAdminUsage contains usage summary and quota for an admin.
type OpenVPNAdminUsage struct {
	AdminID        int     `json:"admin_id"`
	Username       string  `json:"username"`
	RoleName       string  `json:"role_name"`
	ClientCount    int     `json:"client_count"`
	OnlineCount    int     `json:"online_count"`
	TotalUp        int64   `json:"total_up"`
	TotalDown      int64   `json:"total_down"`
	TotalUsed      int64   `json:"total_used"`
	TrafficUsedStr string  `json:"traffic_used_str"`
	DataLimit      int64   `json:"data_limit"`
	DataLimitStr   string  `json:"data_limit_str"`
	UsagePercent   float64 `json:"usage_percent"`
	IsLimited      bool    `json:"is_limited"`
	Status         string  `json:"status"`
}

// OpenVPNStatus contains overall OpenVPN server status and client list.
type OpenVPNStatus struct {
	Installed          bool                     `json:"installed"`
	Running            bool                     `json:"running"`
	Port               int                      `json:"port"`
	Proto              string                   `json:"proto"`
	Subnet             string                   `json:"subnet"`
	DirectIP           string                   `json:"direct_ip"`
	IranIP             string                   `json:"iran_ip"`
	RemoteHost         string                   `json:"remote_host"`
	RemotePort         int                      `json:"remote_port"`
	SubscriptionDomain string                   `json:"subscription_domain"`
	TotalClients       int                      `json:"total_clients"`
	OnlineClients      int                      `json:"online_clients"`
	TotalUp            int64                    `json:"total_up"`
	TotalDown          int64                    `json:"total_down"`
	TotalUsed          int64                    `json:"total_used"`
	TotalUsedStr       string                   `json:"total_used_str"`
	TotalUpStr         string                   `json:"total_up_str"`
	TotalDownStr       string                   `json:"total_down_str"`
	ConnectedClients   []OpenVPNConnectedClient `json:"connected_clients"`
	Clients            []OpenVPNClientInfo      `json:"clients"`
	AdminStats         []OpenVPNAdminUsage      `json:"admin_stats"`
	// Inbounds lists every openvpn VpnInbound (always present, possibly
	// empty on a fresh install before the registry migration ran).
	Inbounds []model.VpnInbound `json:"inbounds"`
}

// OpenVPNService manages OpenVPN server, easy-rsa certificates, client configs, and accounting.
type OpenVPNService struct {
	lock sync.Mutex
}

func NewOpenVPNService() *OpenVPNService {
	return &OpenVPNService{}
}

func (s *OpenVPNService) execPrivileged(ctx context.Context, name string, args ...string) ([]byte, error) {
	// Shared engine with the other VPN modules (module_common.go): the
	// systemd-run attempt is probe-bounded so a degraded dbus can no
	// longer consume the caller's whole context before the fallback.
	return execModulePrivileged(ctx, name, args...)
}

func (s *OpenVPNService) execPrivilegedBash(ctx context.Context, script string) ([]byte, error) {
	return execModuleBash(ctx, script)
}

// FormatBytes formats byte counts into human-readable strings (MB/GB).
func FormatBytes(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	} else if bytes < 1024*1024 {
		return fmt.Sprintf("%.2f KB", float64(bytes)/1024)
	} else if bytes < 1024*1024*1024 {
		return fmt.Sprintf("%.2f MB", float64(bytes)/(1024*1024))
	}
	return fmt.Sprintf("%.2f GB", float64(bytes)/(1024*1024*1024))
}

// KillClient disconnects any active OpenVPN session matching common_name.
// It tries the management socket of every inbound the client is entitled
// to, so a client connected on a non-default inbound is kicked too.
func (s *OpenVPNService) KillClient(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	var firstErr error
	killed := false
	for _, addr := range s.entitledMgmtAddrs(name) {
		sessions, _ := s.QueryManagementSessionsFor(addr)
		if err := s.killClientAt(addr, name, sessions); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		killed = true
	}
	if !killed {
		return firstErr
	}
	return nil
}

// QueryManagementSessions reads all live connected sessions from the
// default inbound's management interface.
func (s *OpenVPNService) QueryManagementSessions() ([]OpenVPNLiveSession, error) {
	return s.queryManagementSessionsAt(getMgmtAddress())
}

// queryManagementSessionsAt reads live sessions from one management socket.
func (s *OpenVPNService) queryManagementSessionsAt(mgmtAddr string) ([]OpenVPNLiveSession, error) {
	conn, err := net.DialTimeout("tcp", effectiveMgmtAddr(mgmtAddr), 1*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	reader := bufio.NewReader(conn)
	_, _ = reader.ReadString('\n') // read banner

	_, err = fmt.Fprintf(conn, "status 2\n")
	if err != nil {
		return nil, err
	}

	var sessions []OpenVPNLiveSession
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimSpace(line)
		if line == "END" {
			break
		}
		if strings.HasPrefix(line, "CLIENT_LIST,") {
			parts := strings.Split(line, ",")
			// CLIENT_LIST,Common Name,Real Address,Virtual Address,Virtual IPv6 Address,Bytes Received,Bytes Sent,Connected Since,Connected Since (time_t),Username
			if len(parts) >= 8 {
				cn := strings.TrimSpace(parts[1])
				realAddr := strings.TrimSpace(parts[2])
				virtAddr := ""
				if len(parts) >= 4 {
					virtAddr = strings.TrimSpace(parts[3])
				}
				// A row with no common name yet but a username is a
				// client that has NOT finished authenticating: the
				// TLS handshake is done, the tunnel is not — the
				// Virtual Address column is still empty and the
				// bytes are handshake bytes only. Promoting the
				// username to a client name credited ~3 KB per
				// failed AUTH_FAILED dial to the victim's totals
				// (and an attacker could exhaust a victim's quota
				// by dialing with their username and a wrong
				// password). Only promote once the session holds a
				// tunnel address, i.e. it really authenticated —
				// which also keeps cert-less userpass sessions
				// (common_name UNDEF, username set, address
				// assigned) counted.
				if (cn == "UNDEF" || cn == "") && virtAddr != "" && len(parts) >= 10 {
					uCol := strings.TrimSpace(parts[9])
					if uCol != "" && uCol != "UNDEF" {
						cn = uCol
					}
				}
				if cn == "UNDEF" || cn == "" {
					if db := database.GetDB(); db != nil {
						portPart := ""
						if idx := strings.LastIndex(realAddr, ":"); idx != -1 {
							portPart = realAddr[idx+1:]
						}
						var sName string
						if portPart != "" {
							_ = db.Raw("SELECT name FROM open_vpn_sessions WHERE real_port = ? LIMIT 1", portPart).Scan(&sName)
						}
						if sName == "" && virtAddr != "" {
							_ = db.Raw("SELECT name FROM open_vpn_sessions WHERE virtual_ip = ? LIMIT 1", virtAddr).Scan(&sName)
						}
						if sName != "" {
							cn = sName
						}
					}
				}
				rx, _ := strconv.ParseInt(parts[5], 10, 64)
				tx, _ := strconv.ParseInt(parts[6], 10, 64)
				since := parts[7]
				sessions = append(sessions, OpenVPNLiveSession{
					CommonName:     cn,
					RealAddress:    realAddr,
					VirtualAddress: virtAddr,
					BytesReceived:  rx,
					BytesSent:      tx,
					ConnectedSince: since,
				})
			}
		}
	}
	return sessions, nil
}

// ApplyLiveSessionDeltas computes byte deltas from active sessions, persists cumulative
// traffic to open_vpn_users, and synchronizes open_vpn_sessions state.
// The passed list is treated as the COMPLETE live set: stored sessions
// missing from it are ended and pruned. Callers whose snapshot may not
// cover every inbound must use ApplyLiveSessionDeltasPartial instead.
func (s *OpenVPNService) ApplyLiveSessionDeltas(liveSessions []OpenVPNLiveSession) error {
	return s.applyLiveSessionDeltas(liveSessions, true)
}

// ApplyLiveSessionDeltasPartial is ApplyLiveSessionDeltas for a
// snapshot that covers only some inbounds (a scoped status view, or an
// aggregate poll where a daemon failed to answer). Deltas for the
// sessions present are credited exactly as in the full variant, but
// stored sessions are NEVER pruned: the snapshot says nothing about
// inbounds it does not cover, and deleting their rows would re-credit
// their full counters on the next complete poll (double counting).
// Pruning happens on the next full-coverage pass.
func (s *OpenVPNService) ApplyLiveSessionDeltasPartial(liveSessions []OpenVPNLiveSession) error {
	return s.applyLiveSessionDeltas(liveSessions, false)
}

func (s *OpenVPNService) applyLiveSessionDeltas(liveSessions []OpenVPNLiveSession, prune bool) error {
	openvpnTrafficMu.Lock()
	defer openvpnTrafficMu.Unlock()

	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}

	var existingSessions []model.OpenVPNSession
	_ = db.Find(&existingSessions).Error
	sessionMap := make(map[string]*model.OpenVPNSession, len(existingSessions))
	for i := range existingSessions {
		sess := &existingSessions[i]
		key := strings.ToLower(sess.Name) + "|" + sess.RealIp + ":" + sess.RealPort
		sessionMap[key] = sess
	}

	activeKeys := make(map[string]bool)
	nowMs := time.Now().UnixMilli()

	type trafficDelta struct {
		up   int64
		down int64
	}
	userDeltas := make(map[string]*trafficDelta)

	for _, sess := range liveSessions {
		cn := strings.TrimSpace(sess.CommonName)
		if cn == "" || cn == "UNDEF" {
			continue
		}
		// A row with no tunnel address has not finished authenticating:
		// a cert-bearing pre-auth client already carries its cert CN in
		// the management row, so the CN check above cannot tell it
		// apart from a live session — but the Virtual Address column is
		// still empty and the bytes are handshake bytes only. Crediting
		// them charged ~3 KB per failed AUTH_FAILED dial to the victim's
		// totals (and let anyone exhaust a victim's quota by dialing
		// with their username and a wrong password). Only a session
		// holding a tunnel address really authenticated.
		if strings.TrimSpace(sess.VirtualAddress) == "" {
			continue
		}
		realAddr := strings.TrimSpace(sess.RealAddress)
		realIp := realAddr
		realPort := ""
		if idx := strings.LastIndex(realAddr, ":"); idx != -1 {
			realIp = realAddr[:idx]
			realPort = realAddr[idx+1:]
		}

		key := strings.ToLower(cn) + "|" + realIp + ":" + realPort
		activeKeys[key] = true

		var deltaRx, deltaTx int64
		existing, found := sessionMap[key]
		if found {
			if sess.BytesReceived >= existing.LastRx {
				deltaRx = sess.BytesReceived - existing.LastRx
			} else {
				deltaRx = sess.BytesReceived
			}
			if sess.BytesSent >= existing.LastTx {
				deltaTx = sess.BytesSent - existing.LastTx
			} else {
				deltaTx = sess.BytesSent
			}

			existing.LastRx = sess.BytesReceived
			existing.LastTx = sess.BytesSent
			existing.UpdatedAt = nowMs
			_ = db.Model(existing).Updates(map[string]any{
				"last_rx":    sess.BytesReceived,
				"last_tx":    sess.BytesSent,
				"updated_at": nowMs,
			}).Error
		} else {
			deltaRx = sess.BytesReceived
			deltaTx = sess.BytesSent
			newSession := &model.OpenVPNSession{
				Name:        cn,
				RealIp:      realIp,
				RealPort:    realPort,
				LastRx:      sess.BytesReceived,
				LastTx:      sess.BytesSent,
				ConnectedAt: nowMs,
				UpdatedAt:   nowMs,
			}
			_ = db.Create(newSession).Error
			sessionMap[key] = newSession
		}

		if deltaRx > 0 || deltaTx > 0 {
			d, exists := userDeltas[cn]
			if !exists {
				d = &trafficDelta{}
				userDeltas[cn] = d
			}
			d.up += deltaRx
			d.down += deltaTx
		}
	}

	if prune {
		for key, existing := range sessionMap {
			if !activeKeys[key] {
				_ = db.Delete(existing).Error
			}
		}
	}

	for name, delta := range userDeltas {
		if delta.up > 0 || delta.down > 0 {
			_ = db.Model(&model.OpenVPNUser{}).
				Where("LOWER(name) = ?", strings.ToLower(name)).
				Updates(map[string]any{
					"up":   gorm.Expr("up + ?", delta.up),
					"down": gorm.Expr("down + ?", delta.down),
				}).Error
		}
	}

	return nil
}

// SyncTraffic scrapes live sessions from every inbound's management
// socket and records the combined traffic deltas in DB. Sessions are
// aggregated first and applied in one pass so the delta bookkeeping
// never mistakes a session on another inbound for a disconnect. When
// a daemon fails to answer, the snapshot is partial: deltas are still
// credited, but nothing is pruned — the down inbound's sessions are
// credited by delta (not in full) once it answers again.
func (s *OpenVPNService) SyncTraffic() error {
	sessions, complete := s.aggregateSessionsWithCoverage()
	if complete {
		return s.ApplyLiveSessionDeltas(sessions)
	}
	return s.ApplyLiveSessionDeltasPartial(sessions)
}

// SyncAllCCD synchronizes all client CCD files against current database quotas and expiration state.
func (s *OpenVPNService) SyncAllCCD() error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}

	var users []model.OpenVPNUser
	if err := db.Find(&users).Error; err != nil {
		return err
	}

	nowMs := time.Now().UnixMilli()

	var allAdmins []model.User
	_ = db.Find(&allAdmins).Error
	adminLimitMap := make(map[int]bool)
	for _, a := range allAdmins {
		if a.DataLimit > 0 && a.UsedBytes >= a.DataLimit {
			adminLimitMap[a.Id] = true
		}
	}

	liveSessions := s.aggregateSessions()
	onlineMap := make(map[string]bool)
	for _, sess := range liveSessions {
		// Same pre-auth rule as the accounting fold: a row with no
		// tunnel address is a handshake in progress, not a live client.
		if sess.CommonName != "" && sess.CommonName != "UNDEF" && sess.VirtualAddress != "" {
			onlineMap[strings.ToLower(sess.CommonName)] = true
		}
	}

	// CCD entries are keyed by client NAME inside each inbound's CCD
	// dir, and the two OpenVPN scopes may hold different users with the
	// same name: each user is therefore synced against THEIR OWN
	// scope's inbounds only, so one surface's sync can never write or
	// remove the other surface's entries.
	inboundsByScope := map[string][]model.VpnInbound{
		model.VpnScopeInbound: s.listOpenVPNInboundsScoped(model.VpnScopeInbound),
		model.VpnScopeModule:  s.listOpenVPNInboundsScoped(model.VpnScopeModule),
	}
	var firstErr error
	for i := range users {
		u := &users[i]
		shouldBlock := openVPNUserBlocked(u, adminLimitMap, nowMs)
		if inbounds := inboundsByScope[u.EffectiveScope()]; len(inbounds) > 0 {
			if err := s.syncCCDForUser(u, inbounds, shouldBlock); err != nil && firstErr == nil {
				firstErr = err
			}
		} else {
			if err := setClientBlocked(u.Name, shouldBlock); err != nil && firstErr == nil {
				firstErr = err
			}
		}

		if shouldBlock && onlineMap[strings.ToLower(u.Name)] {
			_ = s.KillClient(u.Name)
		}
	}

	if firstErr != nil {
		return fmt.Errorf("CCD sync failed: %w", firstErr)
	}
	return nil
}

// EnforceDeviceLimits terminates excess active OpenVPN sessions exceeding user.LimitIP.
func (s *OpenVPNService) EnforceDeviceLimits() {
	db := database.GetDB()
	if db == nil {
		return
	}

	var limitedUsers []*model.OpenVPNUser
	if err := db.Where("limit_ip > 0").Find(&limitedUsers).Error; err != nil || len(limitedUsers) == 0 {
		return
	}

	userLimitMap := make(map[string]int)
	for _, u := range limitedUsers {
		userLimitMap[strings.ToLower(strings.TrimSpace(u.Name))] = u.LimitIP
	}

	// Group sessions by common name ACROSS all inbounds: the device
	// limit is per client, not per inbound. Each session remembers the
	// management socket it lives on so excess sessions are killed on
	// the right instance.
	type locatedSession struct {
		addr string
		sess OpenVPNLiveSession
	}
	sessionsByCN := make(map[string][]locatedSession)
	for addr, sessions := range s.sessionsByMgmt() {
		for _, sess := range sessions {
			cn := strings.ToLower(strings.TrimSpace(sess.CommonName))
			if cn == "" || cn == "undef" || cn == "server" {
				continue
			}
			if _, ok := userLimitMap[cn]; ok {
				sessionsByCN[cn] = append(sessionsByCN[cn], locatedSession{addr, sess})
			}
		}
	}

	if len(sessionsByCN) == 0 {
		return
	}

	for cn, userSessions := range sessionsByCN {
		limit := userLimitMap[cn]
		if limit <= 0 || len(userSessions) <= limit {
			continue
		}
		// Kill excess sessions beyond limit, each on its own socket.
		conns := map[string]net.Conn{}
		defer func() {
			for _, conn := range conns {
				_ = conn.Close()
			}
		}()
		for i := limit; i < len(userSessions); i++ {
			ls := userSessions[i]
			if ls.sess.RealAddress == "" {
				continue
			}
			conn, ok := conns[ls.addr]
			if !ok {
				dialed, dialErr := net.DialTimeout("tcp", effectiveMgmtAddr(ls.addr), 1*time.Second)
				if dialErr != nil {
					continue
				}
				_ = dialed.SetDeadline(time.Now().Add(2 * time.Second))
				conns[ls.addr] = dialed
				conn = dialed
			}
			_, _ = fmt.Fprintf(conn, "kill %s\n", ls.sess.RealAddress)
		}
	}
}

// SyncTrafficAndEnforceLimits performs both delta traffic sync, CCD quota enforcement, and device limit enforcement.
func (s *OpenVPNService) SyncTrafficAndEnforceLimits() {
	if err := s.SyncTraffic(); err != nil {
		logger.Errorf("openvpn: traffic sync failed: %v", err)
	}
	if err := s.SyncAllCCD(); err != nil {
		// Job context: the log is the surface — a failed CCD sync means
		// blocked/expired clients keep connecting on stale entries.
		logger.Errorf("openvpn: %v", err)
	}
	s.EnforceDeviceLimits()
}

// isPortInUseByInbounds checks if a given port is already used by an active Xray inbound.
func isPortInUseByInbounds(port int) (bool, string) {
	db := database.GetDB()
	if db == nil {
		return false, ""
	}
	var inbounds []model.Inbound
	if err := db.Where("enable = ? AND port = ?", true, port).Find(&inbounds).Error; err == nil && len(inbounds) > 0 {
		return true, fmt.Sprintf("پورت %d توسط اینباند فعال «%s» (%s) در حال استفاده است. لطفاً جهت جلوگیری از قطعی VLESS از پورت دیگری استفاده کنید.", port, inbounds[0].Remark, inbounds[0].Protocol)
	}
	return false, ""
}

// PurgeRogueRedirects actively purges any legacy or rogue PREROUTING REDIRECT rules targeting OpenVPN so VLESS / Xray ports and Tunnels are never hijacked.
func (s *OpenVPNService) PurgeRogueRedirects() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	script := `
iptables -t nat -S PREROUTING 2>/dev/null | grep -E -- '(-j REDIRECT|--to-ports)' | while read -r r; do
    del_r=$(echo "$r" | sed 's/^-A/-D/')
    iptables -t nat $del_r 2>/dev/null || true
done
`
	_, _ = s.execPrivilegedBash(ctx, script)
}

const openvpnVerifyPyScript = `#!/usr/bin/env python3
"""
NOVA-X-PANEL OpenVPN Authentication Verifier Hook
Invoked by OpenVPN: auth-user-pass-verify <cred_file_path> via-file
Supports both PostgreSQL (XUI_DB_TYPE=postgres) and SQLite (/etc/x-ui/x-ui.db)
"""
import sys
import os
import time

LOG_PATH = "/var/log/openvpn_auth_exec.log"

def log_debug(msg):
    try:
        with open(LOG_PATH, "a") as f:
            f.write(f"{time.strftime('%Y-%m-%d %H:%M:%S')} [VERIFY] {msg}\n")
    except Exception:
        pass

class DB:
    def __init__(self):
        self.backend, self.conn = self._connect()
        if not self.conn:
            raise RuntimeError("No database connection available")

    def _connect(self):
        db_type = os.environ.get("XUI_DB_TYPE", "")
        dsn = os.environ.get("XUI_DB_DSN", "")
        if os.path.exists("/etc/default/x-ui"):
            try:
                with open("/etc/default/x-ui") as f:
                    for line in f:
                        line = line.strip()
                        if line.startswith("XUI_DB_TYPE="):
                            db_type = line.split("=", 1)[1].strip().strip("\"'")
                        elif line.startswith("XUI_DB_DSN="):
                            dsn = line.split("=", 1)[1].strip().strip("\"'")
            except Exception:
                pass

        if db_type == "postgres" and dsn:
            try:
                import psycopg2
                conn = psycopg2.connect(dsn)
                return "postgres", conn
            except Exception as e:
                log_debug(f"psycopg2 connect failed: {e}")

        db_path = os.environ.get("XUI_DB_PATH", "").strip() or "/etc/x-ui/x-ui.db"
        if os.path.exists(db_path):
            try:
                import sqlite3
                conn = sqlite3.connect(db_path, timeout=5.0)
                return "sqlite", conn
            except Exception as e:
                log_debug(f"sqlite3 connect failed: {e}")

        return None, None

    def query_one(self, sql_pg, sql_lite, params):
        cur = self.conn.cursor()
        try:
            if self.backend == "postgres":
                cur.execute(sql_pg, params)
            else:
                cur.execute(sql_lite, params)
            return cur.fetchone()
        finally:
            cur.close()

    def close(self):
        try:
            self.conn.close()
        except Exception:
            pass

def daemon_requires_password():
    """Whether the invoking daemon authenticates by password.

    OpenVPN exports the daemon's own config path to hooks in the
    "config" environment variable. A userpass config is password-based
    in both of its renderings: the legacy one renders
    "verify-client-cert none" (the client certificate is not a
    credential there, so the password is the ONLY factor), and the
    current one renders "verify-client-cert optional" together with
    "auth-user-pass-optional" (certificates are verified when
    presented, but password sign-in stays mandatory for
    username+password users — this hook enforces it). certpass and
    cert configs verify the certificate and render neither marker, so
    an empty stored password stays tolerable on them: the certificate
    is the first factor and the password an optional second one. An
    unreadable or missing config fails closed: the daemon is treated
    as password-based.
    """
    conf = os.environ.get("config", "").strip()
    if not conf:
        return True
    try:
        with open(conf, "r", encoding="utf-8", errors="ignore") as f:
            for line in f:
                parts = line.split()
                if not parts:
                    continue
                directive = parts[0].lower()
                if directive == "auth-user-pass-optional":
                    return True
                if len(parts) >= 2 and directive == "verify-client-cert" and parts[1].lower() == "none":
                    return True
        return False
    except Exception:
        return True

def daemon_verifies_certs():
    """Positive evidence that the invoking daemon verifies client
    certificates against the CA: its config (the "config" environment
    variable OpenVPN exports to hooks) is readable and does NOT carry
    "verify-client-cert none". A missing or unreadable config is NOT
    evidence — certificate-only authentication fails closed on it, so
    a daemon still running a pre-transition config can never accept a
    certificate it did not actually verify.
    """
    conf = os.environ.get("config", "").strip()
    if not conf:
        return False
    try:
        with open(conf, "r", encoding="utf-8", errors="ignore") as f:
            for line in f:
                parts = line.split()
                if len(parts) >= 2 and parts[0].lower() == "verify-client-cert" and parts[1].lower() == "none":
                    return False
        return True
    except Exception:
        return False

def main():
    if len(sys.argv) < 2:
        log_debug("Rejected: no arguments provided")
        sys.exit(1)

    cred_file = sys.argv[1]
    username = ""
    password = ""
    if os.path.isfile(cred_file):
        try:
            with open(cred_file, "r", encoding="utf-8", errors="ignore") as f:
                lines = f.read().splitlines()
                if len(lines) > 0:
                    username = lines[0].strip()
                if len(lines) > 1:
                    password = lines[1].strip()
        except Exception as e:
            log_debug(f"Failed to read cred_file: {e}")
            sys.exit(1)

    # The RAW presented username, captured before any common_name
    # substitution: the cert-only branch judges what the client
    # actually sent, not the identity the certificate supplied.
    raw_username = username

    common_name = os.environ.get("common_name", "").strip()
    remote_ip = os.environ.get("untrusted_ip", "").strip()

    # If certificate common_name is present and valid, enforce that username must match common_name
    if common_name and common_name != "UNDEF" and common_name != "server":
        if username and username.lower() != common_name.lower():
            log_debug(f"REJECT: username mismatch! cert cn='{common_name}' != user='{username}' (IP: {remote_ip})")
            sys.exit(1)
        if not username:
            username = common_name

    if not username or username == "server":
        log_debug(f"REJECT: invalid or empty username (cn='{common_name}')")
        sys.exit(1)

    try:
        db = DB()
    except Exception as e:
        log_debug(f"REJECT: Database connection failed: {e}")
        sys.exit(1)

    try:
        row = db.query_one(
            "SELECT password, enable, expiry_time, total_gb, up, down, cert_only FROM open_vpn_users WHERE LOWER(name) = LOWER(%s);",
            "SELECT password, enable, expiry_time, total_gb, up, down, cert_only FROM open_vpn_users WHERE LOWER(name) = LOWER(?);",
            (username,)
        )
        db.close()

        if not row:
            log_debug(f"REJECT: User '{username}' NOT found in database")
            sys.exit(1)

        db_password, enable, expiry_time, total_gb, up, down, cert_only = row

        # 1. Enable check
        if not enable:
            log_debug(f"REJECT: User '{username}' is DISABLED")
            sys.exit(1)

        # 2. Credential check.
        if cert_only:
            # Certificate-only account: the client certificate is the
            # sole credential and any presented password is ignored.
            # The identity must come FROM that certificate: a valid
            # common_name (the CN-binding check above has already
            # rejected a presented username that disagrees with it),
            # and the daemon must positively verify certificates —
            # under "verify-client-cert none" (or an unreadable
            # config) the CN is an unverified claim, so fail closed.
            if not common_name or common_name in ("UNDEF", "server"):
                log_debug(f"REJECT: cert-only user '{username}' presented no client certificate (cn='{common_name}')")
                sys.exit(1)
            if raw_username and raw_username.lower() != common_name.lower():
                log_debug(f"REJECT: cert-only user '{username}' presented username '{raw_username}' != cert cn='{common_name}'")
                sys.exit(1)
            if not daemon_verifies_certs():
                log_debug(f"REJECT: cert-only user '{username}' but the daemon does not verify client certificates")
                sys.exit(1)
        # If user has a password in DB, verify exact match
        elif db_password and str(db_password).strip() != "":
            if password != str(db_password).strip():
                log_debug(f"REJECT: User '{username}' password mismatch! Provided wrong password from {remote_ip}")
                sys.exit(1)
        elif daemon_requires_password():
            # Empty stored password on a password-based (userpass)
            # daemon: there is no certificate factor to fall back on,
            # so skipping the check would let ANY password in. Reject.
            # (On cert-verifying daemons the certificate remains the
            # credential and an empty password stays tolerated.)
            log_debug(f"REJECT: User '{username}' has an empty password on a password-based daemon")
            sys.exit(1)

        # 3. Expiry check
        now_ms = int(time.time() * 1000)
        expiry_val = int(expiry_time or 0)
        if expiry_val > 0 and now_ms >= expiry_val:
            log_debug(f"REJECT: User '{username}' is EXPIRED")
            sys.exit(1)

        # 4. Traffic quota check
        total_used = int(up or 0) + int(down or 0)
        quota_gb = int(total_gb or 0)
        if quota_gb > 0 and total_used >= (quota_gb * 1024 * 1024 * 1024):
            log_debug(f"REJECT: User '{username}' traffic limit exceeded ({total_used} >= {quota_gb}GB)")
            sys.exit(1)

        log_debug(f"ACCEPT: User '{username}' auth verified successfully from {remote_ip}")
        sys.exit(0)

    except Exception as e:
        log_debug(f"ERROR: Exception verifying user '{username}': {e}")
        sys.exit(1)

if __name__ == "__main__":
    main()
`

const openvpnAuthPyScript = `#!/usr/bin/env python3
"""
NOVA-X-PANEL OpenVPN Client Connect & Disconnect Hook
Enforces:
  - Account enabled / disabled status
  - Expiry date & traffic quota
  - Mandatory password check if user has password set in DB
  - Concurrent device / IP limit (LimitIP) queried against OpenVPN live management socket
  - Traffic delta accounting on disconnect
Supports both PostgreSQL (XUI_DB_TYPE=postgres) and SQLite (/etc/x-ui/x-ui.db)
"""
import sys
import os
import time
import socket

LOG_PATH = "/var/log/openvpn_auth_exec.log"
MGMT_HOST = "127.0.0.1"
MGMT_PORT = 7505

def log_debug(msg):
    try:
        with open(LOG_PATH, "a") as f:
            f.write(f"{time.strftime('%Y-%m-%d %H:%M:%S')} {msg}\n")
    except Exception:
        pass

def count_live_sessions_mgmt(target_cn, exclude_real_port=None):
    """Query OpenVPN management socket to get live session count for user."""
    try:
        s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        s.settimeout(1.5)
        s.connect((MGMT_HOST, MGMT_PORT))
        _ = s.recv(512)
        s.sendall(b"status 2\n")
        data = b""
        while True:
            chunk = s.recv(4096)
            if not chunk:
                break
            data += chunk
            if b"END\r\n" in data or b"END\n" in data:
                break
        try:
            s.sendall(b"quit\n")
        except Exception:
            pass
        s.close()

        count = 0
        target = target_cn.lower().strip()
        lines = data.decode("utf-8", errors="ignore").splitlines()
        for line in lines:
            if line.startswith("CLIENT_LIST,"):
                parts = line.split(",")
                if len(parts) >= 3:
                    cn = parts[1].strip().lower()
                    uname = parts[9].strip().lower() if len(parts) >= 10 else ""
                    real_addr = parts[2].strip()
                    port = real_addr.split(":")[-1] if ":" in real_addr else ""
                    if exclude_real_port and port == exclude_real_port:
                        continue
                    if cn == target or (uname and uname == target):
                        count += 1
        return count
    except Exception as e:
        log_debug(f"MGMT query error: {e}")
        return -1

class DB:
    def __init__(self):
        self.backend, self.conn = self._connect()
        if not self.conn:
            raise RuntimeError("No database connection available")

    def _connect(self):
        db_type = os.environ.get("XUI_DB_TYPE", "")
        dsn = os.environ.get("XUI_DB_DSN", "")
        if os.path.exists("/etc/default/x-ui"):
            try:
                with open("/etc/default/x-ui") as f:
                    for line in f:
                        line = line.strip()
                        if line.startswith("XUI_DB_TYPE="):
                            db_type = line.split("=", 1)[1].strip().strip("\"'")
                        elif line.startswith("XUI_DB_DSN="):
                            dsn = line.split("=", 1)[1].strip().strip("\"'")
            except Exception:
                pass

        if db_type == "postgres" and dsn:
            try:
                import psycopg2
                conn = psycopg2.connect(dsn)
                return "postgres", conn
            except Exception as e:
                log_debug(f"psycopg2 connect failed: {e}")

        db_path = os.environ.get("XUI_DB_PATH", "").strip() or "/etc/x-ui/x-ui.db"
        if os.path.exists(db_path):
            try:
                import sqlite3
                conn = sqlite3.connect(db_path, timeout=5.0)
                return "sqlite", conn
            except Exception as e:
                log_debug(f"sqlite3 connect failed: {e}")

        return None, None

    def query_one(self, sql_pg, sql_lite, params):
        cur = self.conn.cursor()
        try:
            if self.backend == "postgres":
                cur.execute(sql_pg, params)
            else:
                cur.execute(sql_lite, params)
            return cur.fetchone()
        finally:
            cur.close()

    def query_all(self, sql_pg, sql_lite, params=()):
        cur = self.conn.cursor()
        try:
            if self.backend == "postgres":
                cur.execute(sql_pg, params)
            else:
                cur.execute(sql_lite, params)
            return cur.fetchall()
        finally:
            cur.close()

    def execute(self, sql_pg, sql_lite, params=()):
        cur = self.conn.cursor()
        try:
            if self.backend == "postgres":
                cur.execute(sql_pg, params)
            else:
                cur.execute(sql_lite, params)
            self.conn.commit()
        finally:
            cur.close()

    def close(self):
        try:
            self.conn.close()
        except Exception:
            pass

def main():
    script_type = os.environ.get("script_type", "")
    cn = os.environ.get("common_name", "").strip() or os.environ.get("username", "").strip()
    username_env = os.environ.get("username", "").strip()

    if cn == "server" or not cn or cn == "UNDEF":
        if username_env and username_env != "UNDEF":
            cn = username_env

    t_ip = os.environ.get("trusted_ip", "").strip() or os.environ.get("untrusted_ip", "").strip()
    t_port = os.environ.get("trusted_port", "").strip() or os.environ.get("untrusted_port", "").strip()
    v_ip = os.environ.get("ifconfig_pool_remote_ip", "").strip()
    now_ms = int(time.time() * 1000)

    try:
        db = DB()
    except Exception as e:
        log_debug(f"DB init failed: {e}")
        sys.exit(1)

    # 1. Handle Disconnect
    if script_type == "client-disconnect":
        bytes_rx = os.environ.get("bytes_received")
        bytes_tx = os.environ.get("bytes_sent")
        try:
            # Only credit a disconnect that held a tunnel address
            # (ifconfig_pool_remote_ip). OpenVPN runs
            # client-disconnect for failed authentications too, with
            # bytes_received/sent holding the TLS handshake bytes and
            # no tunnel IP ever assigned — crediting those inflated
            # the user's totals by ~3 KB per failed AUTH_FAILED dial
            # (and an attacker could exhaust a victim's quota by
            # dialing with their username and a wrong password). The
            # live poll credits real sessions as they run; the
            # disconnect hook only ever owes the tail of a session
            # that actually connected. The session-row DELETE below
            # still runs for every disconnect.
            if bytes_rx is not None and bytes_tx is not None and cn and v_ip:
                try:
                    rx = int(bytes_rx)
                    tx = int(bytes_tx)
                    # D5: the live poll (ApplyLiveSessionDeltas)
                    # already credits deltas as the session runs, so
                    # credit only the remainder not yet counted —
                    # crediting the full totals here counted every
                    # byte twice. The session row is deleted just
                    # below, so its last_rx/last_tx are the final
                    # polled values. A lookup failure (or a missing
                    # row, e.g. after a panel restart) falls back to
                    # the full totals, the old behaviour.
                    last_rx, last_tx = 0, 0
                    try:
                        if t_port:
                            sess = db.query_one(
                                "SELECT last_rx, last_tx FROM open_vpn_sessions WHERE real_port = %s;",
                                "SELECT last_rx, last_tx FROM open_vpn_sessions WHERE real_port = ?;",
                                (t_port,)
                            )
                        elif cn:
                            sess = db.query_one(
                                "SELECT last_rx, last_tx FROM open_vpn_sessions WHERE LOWER(name) = LOWER(%s);",
                                "SELECT last_rx, last_tx FROM open_vpn_sessions WHERE LOWER(name) = LOWER(?);",
                                (cn,)
                            )
                        else:
                            sess = None
                        if sess:
                            last_rx = int(sess[0] or 0)
                            last_tx = int(sess[1] or 0)
                    except Exception as e:
                        log_debug(f"Disconnect session lookup failed, crediting full totals: {e}")
                    rem_rx = rx - last_rx
                    if rem_rx < 0:
                        rem_rx = 0
                    rem_tx = tx - last_tx
                    if rem_tx < 0:
                        rem_tx = 0
                    db.execute(
                        "UPDATE open_vpn_users SET up = up + %s, down = down + %s, updated_at = %s WHERE LOWER(name) = LOWER(%s);",
                        "UPDATE open_vpn_users SET up = up + ?, down = down + ?, updated_at = ? WHERE LOWER(name) = LOWER(?);",
                        (rem_rx, rem_tx, now_ms, cn)
                    )
                except Exception as e:
                    log_debug(f"Disconnect accounting error: {e}")
            elif bytes_rx is not None and bytes_tx is not None and cn:
                log_debug(f"[DISCONNECT-SKIP] unauthenticated disconnect for '{cn}': no tunnel IP, handshake bytes rx={bytes_rx} tx={bytes_tx} not credited")
            if t_port:
                db.execute(
                    "DELETE FROM open_vpn_sessions WHERE real_port = %s;",
                    "DELETE FROM open_vpn_sessions WHERE real_port = ?;",
                    (t_port,)
                )
            elif cn:
                db.execute(
                    "DELETE FROM open_vpn_sessions WHERE LOWER(name) = LOWER(%s);",
                    "DELETE FROM open_vpn_sessions WHERE LOWER(name) = LOWER(?);",
                    (cn,)
                )
            db.close()
        except Exception as e:
            log_debug(f"Disconnect DB exception: {e}")
        log_debug(f"[DISCONNECT] cn={cn}, ip={t_ip}:{t_port}, rx={bytes_rx}, tx={bytes_tx}")
        sys.exit(0)

    # 2. Handle Connect
    if script_type == "client-connect" or not script_type:
        try:
            if db.backend == "sqlite":
                db.execute("", '''
                CREATE TABLE IF NOT EXISTS open_vpn_sessions (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    name TEXT NOT NULL,
                    real_ip TEXT NOT NULL,
                    real_port TEXT NOT NULL,
                    virtual_ip TEXT DEFAULT '',
                    last_rx INTEGER DEFAULT 0,
                    last_tx INTEGER DEFAULT 0,
                    connected_at INTEGER NOT NULL,
                    updated_at INTEGER NOT NULL
                );
                ''')

            row = db.query_one(
                "SELECT enable, total_gb, expiry_time, limit_ip, up, down, password FROM open_vpn_users WHERE LOWER(name) = LOWER(%s);",
                "SELECT enable, total_gb, expiry_time, limit_ip, up, down, password FROM open_vpn_users WHERE LOWER(name) = LOWER(?);",
                (cn,)
            )

            if not row:
                db.close()
                log_debug(f"[REJECT-CONNECT] User '{cn}' not in DB")
                sys.exit(1)

            enable, total_gb, expiry_time, limit_ip, up, down, db_password = row

            if not enable:
                db.close()
                log_debug(f"[REJECT-CONNECT] User '{cn}' is disabled")
                sys.exit(1)

            expiry_val = int(expiry_time or 0)
            if expiry_val > 0 and now_ms >= expiry_val:
                db.close()
                log_debug(f"[REJECT-CONNECT] User '{cn}' is expired")
                sys.exit(1)

            total_used = int(up or 0) + int(down or 0)
            quota_gb = int(total_gb or 0)
            if quota_gb > 0 and total_used >= (quota_gb * 1024 * 1024 * 1024):
                db.close()
                log_debug(f"[REJECT-CONNECT] User '{cn}' traffic limit exceeded")
                sys.exit(1)

            # Security check: If user has a password in DB, ensure credentials were provided
            if db_password and str(db_password).strip() != "":
                if not username_env:
                    db.close()
                    log_debug(f"[REJECT-CONNECT] User '{cn}' has password set but client sent no credentials (bypassed auth-user-pass)")
                    sys.exit(1)

            # Check concurrent device / IP limit (LimitIP)
            limit_ip_val = int(limit_ip or 0)
            if limit_ip_val > 0:
                active_count = count_live_sessions_mgmt(cn, exclude_real_port=t_port)
                if active_count < 0:
                    db_rows = db.query_all(
                        "SELECT id, real_port, updated_at FROM open_vpn_sessions WHERE LOWER(name) = LOWER(%s);",
                        "SELECT id, real_port, updated_at FROM open_vpn_sessions WHERE LOWER(name) = LOWER(?);",
                        (cn,)
                    )
                    valid = [r for r in db_rows if (not t_port or str(r[1]) != str(t_port)) and (now_ms - int(r[2] or 0) < 300000)]
                    active_count = len(valid)

                log_debug(f"[LIMIT-CHECK] cn={cn}, active={active_count}, limit={limit_ip_val}, incoming={t_ip}:{t_port}")

                if active_count >= limit_ip_val:
                    db.close()
                    log_debug(f"[REJECT-CONNECT] cn={cn} DEVICE LIMIT REACHED! active={active_count} >= limit={limit_ip_val}")
                    sys.exit(1)

            if t_port:
                if db.backend == "postgres":
                    db.execute(
                        "DELETE FROM open_vpn_sessions WHERE real_port = %s;",
                        "",
                        (t_port,)
                    )
                    db.execute(
                        "INSERT INTO open_vpn_sessions (name, real_ip, real_port, virtual_ip, last_rx, last_tx, connected_at, updated_at) VALUES (%s, %s, %s, %s, 0, 0, %s, %s);",
                        "",
                        (cn, t_ip or "", t_port, v_ip or "", now_ms, now_ms)
                    )
                else:
                    db.execute(
                        "",
                        "INSERT OR REPLACE INTO open_vpn_sessions (name, real_ip, real_port, virtual_ip, connected_at, updated_at) VALUES (?, ?, ?, ?, ?, ?);",
                        (cn, t_ip or "", t_port, v_ip or "", now_ms, now_ms)
                    )

            db.close()
            log_debug(f"[ACCEPT-CONNECT] cn={cn}, ip={t_ip}:{t_port}")
            sys.exit(0)

        except Exception as e:
            log_debug(f"[ERROR-CONNECT] Exception: {e}")
            sys.exit(1)

if __name__ == "__main__":
    main()
`

// deployAuthHooks (re)writes the connect/auth hook scripts the rendered
// server configs reference. A failed write is returned: in the certpass
// and userpass modes OpenVPN cannot authenticate anyone without these
// scripts, so deploying them is part of the config sync, not a nicety.
func (s *OpenVPNService) deployAuthHooks() error {
	binDir := "/usr/local/x-ui/bin"
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return err
	}
	verifyPath := filepath.Join(binDir, "openvpn-verify.py")
	authPath := filepath.Join(binDir, "openvpn-auth.py")

	if err := writeModuleConfigFile(verifyPath, []byte(openvpnVerifyPyScript), 0755); err != nil {
		return fmt.Errorf("write openvpn verify hook: %w", err)
	}
	if err := writeModuleConfigFile(authPath, []byte(openvpnAuthPyScript), 0755); err != nil {
		return fmt.Errorf("write openvpn auth hook: %w", err)
	}
	return nil
}

// openvpnLegacyConfigPatchScript converges the legacy module daemon
// configs (/etc/openvpn/server/server.conf, /etc/openvpn/server.conf)
// at startup: hooks, duplicate-cn, CCD — and, since fixed13, the
// certificate posture of the unified model: "verify-client-cert
// optional" (rewriting a legacy "verify-client-cert none" in place)
// plus "auth-user-pass-optional", so certificate-only users can sign
// in with their certificate while username+password users keep theirs.
// Earlier revisions DELETED auth-user-pass-optional and forced
// verify-client-cert none, which would have reverted the fixed13
// model on every startup. It also strips "username-as-common-name"
// wherever a previous revision added it: the directive empties the
// session common_name for certificate-only clients (they present no
// username), which made the connect hook reject them — the session
// identity must stay the certificate CN (see RenderOpenVPNServerConfig).
// OVPN_LEGACY_CONF_PATHS overrides the config list (tests only);
// production uses the two legacy paths.
const openvpnLegacyConfigPatchScript = `
# Ensure duplicate-cn, client-config-dir, script-security, and auth verification hooks in server.conf
mkdir -p /etc/openvpn/ccd
mkdir -p /usr/local/x-ui/bin
restart_needed=0
for c in ${OVPN_LEGACY_CONF_PATHS:-/etc/openvpn/server/server.conf /etc/openvpn/server.conf}; do
    if [ -f "$c" ]; then
        if ! grep -q "duplicate-cn" "$c"; then
            echo "duplicate-cn" >> "$c"
            restart_needed=1
        fi
        if ! grep -q "client-config-dir" "$c"; then
            echo "client-config-dir /etc/openvpn/ccd" >> "$c"
            restart_needed=1
        fi
        if ! grep -q "script-security" "$c"; then
            echo "script-security 2" >> "$c"
            restart_needed=1
        fi
        if ! grep -q "auth-user-pass-verify" "$c"; then
            echo "auth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file" >> "$c"
            restart_needed=1
        fi
        if ! grep -q "auth-user-pass-optional" "$c"; then
            echo "auth-user-pass-optional" >> "$c"
            restart_needed=1
        fi
        if ! grep -q "client-connect /usr/local/x-ui/bin/openvpn-auth.py" "$c"; then
            echo "client-connect /usr/local/x-ui/bin/openvpn-auth.py" >> "$c"
            restart_needed=1
        fi
        if ! grep -q "client-disconnect /usr/local/x-ui/bin/openvpn-auth.py" "$c"; then
            echo "client-disconnect /usr/local/x-ui/bin/openvpn-auth.py" >> "$c"
            restart_needed=1
        fi
        if grep -q "^verify-client-cert none" "$c"; then
            sed -i 's/^verify-client-cert none.*/verify-client-cert optional/' "$c"
            restart_needed=1
        elif ! grep -q "verify-client-cert optional" "$c"; then
            echo "verify-client-cert optional" >> "$c"
            restart_needed=1
        fi
        sed -i '/client-cert-not-required/d' "$c"
        if grep -q "^username-as-common-name" "$c"; then
            sed -i '/^username-as-common-name/d' "$c"
            restart_needed=1
        fi
        sed -i '/tls-verify/d' "$c"
        # Do not rewrite existing port/proto/MTU/MSS settings here. Static .ovpn
        # files encode these values; changing the server during panel startup can
        # silently disconnect users who have not downloaded a new profile.
    fi
done

if [ "$restart_needed" -eq 1 ]; then
    systemctl stop openvpn@server.service 2>/dev/null || true
    systemctl disable openvpn@server.service 2>/dev/null || true
    systemctl restart openvpn-server@server.service 2>/dev/null || systemctl restart openvpn@server.service 2>/dev/null || systemctl restart openvpn 2>/dev/null || true
fi

`

// EnsureNAT enables IPv4 forwarding and adds iptables MASQUERADE for the VPN subnet,
// while actively removing any dangerous or legacy port redirection rules that conflict with Xray inbounds or Tunnels.
func (s *OpenVPNService) EnsureNAT() {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	if err := s.deployAuthHooks(); err != nil {
		// EnsureNAT has no error return; the log is the surface. The
		// inbound sync path returns the same failure to its caller.
		logger.Errorf("openvpn: deploy auth hooks: %v", err)
	}

	script := `
sysctl -w net.ipv4.ip_forward=1 >/dev/null 2>&1
IFACE=$(ip route show default 2>/dev/null | awk '{print $5}' | head -n1)
[ -z "$IFACE" ] && IFACE="eth0"

# Strictly scoped MASQUERADE only for OpenVPN subnet 10.8.0.0/24 exiting via default WAN interface
iptables -t nat -C POSTROUTING -s 10.8.0.0/24 -o "$IFACE" -j MASQUERADE 2>/dev/null || iptables -t nat -A POSTROUTING -s 10.8.0.0/24 -o "$IFACE" -j MASQUERADE

# Remove any un-scoped blanket MASQUERADE that could hijack GRE/tunnel interfaces
iptables -t nat -D POSTROUTING -s 10.8.0.0/24 -j MASQUERADE 2>/dev/null || true

iptables -C FORWARD -s 10.8.0.0/24 -j ACCEPT 2>/dev/null || iptables -A FORWARD -s 10.8.0.0/24 -j ACCEPT
iptables -C FORWARD -d 10.8.0.0/24 -m state --state RELATED,ESTABLISHED -j ACCEPT 2>/dev/null || iptables -A FORWARD -d 10.8.0.0/24 -m state --state RELATED,ESTABLISHED -j ACCEPT

if [ -f /etc/default/x-ui ] && grep -q "postgres" /etc/default/x-ui; then
    if ! python3 -c "import psycopg2" >/dev/null 2>&1; then
        apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq python3-psycopg2 >/dev/null 2>&1 || true
    fi
fi

` + openvpnLegacyConfigPatchScript + `
# Actively purge any legacy or rogue PREROUTING REDIRECT rules targeting OpenVPN so VLESS / Xray ports are never hijacked
iptables -t nat -S PREROUTING 2>/dev/null | grep -E -- '(-j REDIRECT|--to-ports)' | while read -r r; do
    del_r=$(echo "$r" | sed 's/^-A/-D/')
    iptables -t nat $del_r 2>/dev/null || true
done

# Persist firewall rules so reboot doesn't drop MASQUERADE
netfilter-persistent save >/dev/null 2>&1 || true
`
	_, _ = s.execPrivilegedBash(ctx, script)
	if err := s.SyncAllCCD(); err != nil {
		logger.Errorf("openvpn: %v", err)
	}
}

// GetStatus checks server state, active connections, database records, and issued client certs.
func getOpenVPNSetting(key, fallback string) string {
	db := database.GetDB()
	if db == nil {
		return fallback
	}
	var s model.Setting
	if err := db.Where("key = ?", key).First(&s).Error; err == nil && s.Value != "" {
		return s.Value
	}
	return fallback
}

func setOpenVPNSetting(key, val string) error {
	db := database.GetDB()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	var s model.Setting
	if err := db.Where("key = ?", key).First(&s).Error; err == nil {
		return db.Model(&s).Update("value", val).Error
	}
	return db.Create(&model.Setting{Key: key, Value: val}).Error
}

func GetOpenVPNSubDomain() string {
	return getOpenVPNSetting("openvpn_sub_domain", "")
}

func SetOpenVPNSubDomain(domain string) error {
	domain = strings.TrimSpace(domain)
	if domain != "" {
		parsed, err := url.Parse("https://" + domain)
		if err != nil || parsed.Host != domain || parsed.Hostname() == "" || parsed.User != nil || parsed.Port() != "" {
			return errors.New("subscription domain must be a hostname without scheme, path, or port")
		}
		domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	}
	return setOpenVPNSetting("openvpn_sub_domain", domain)
}

func detectServerIP() string {
	client := http.Client{Timeout: 2 * time.Second}
	for _, u := range []string{"https://api.ipify.org", "https://ifconfig.me/ip", "https://icanhazip.com"} {
		if resp, err := client.Get(u); err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			ip := strings.TrimSpace(string(b))
			if net.ParseIP(ip) != nil {
				return ip
			}
		}
	}
	if conn, err := net.Dial("udp", "1.1.1.1:80"); err == nil {
		defer conn.Close()
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			return addr.IP.String()
		}
	}
	return "127.0.0.1"
}

func getIranTunnelIP() string {
	if data, err := os.ReadFile("/etc/x-ui/tunnel.json"); err == nil {
		var tj struct {
			RemotePub string `json:"remote_pub"`
		}
		if err := json.Unmarshal(data, &tj); err == nil && tj.RemotePub != "" {
			return tj.RemotePub
		}
	}
	if data, err := os.ReadFile("/etc/frp/frpc.toml"); err == nil {
		re := regexp.MustCompile(`serverAddr\s*=\s*"([^"]+)"`)
		if m := re.FindStringSubmatch(string(data)); len(m) > 1 {
			return m[1]
		}
	}
	return ""
}

func (s *OpenVPNService) GetStatus(scopes ...OpenVPNAccessScope) (*OpenVPNStatus, error) {
	return s.getStatus("", scopes...)
}

// GetStatusForInbound is GetStatus scoped to one inbound (ref = "" for
// the default, a numeric id, or an inbound name): port/proto/subnet and
// the online-client view describe that inbound only. The payload always
// carries the full inbounds list either way.
func (s *OpenVPNService) GetStatusForInbound(ref string, scopes ...OpenVPNAccessScope) (*OpenVPNStatus, error) {
	return s.getStatus(ref, scopes...)
}

// adoptIssuedCertUsers creates module-scope user rows for easy-rsa
// client certificates that have no row in ANY scope (knownNames holds
// every existing name), so certs minted outside the panel — or left
// behind when a DB restore rolled the registry back past their
// creation — surface in the module client list instead of staying
// invisible.
//
// Adopted rows are created DISABLED. A leftover cert must never
// resurrect a working account: least of all with the empty password
// this adoption has always written, which a password-based (userpass)
// daemon would otherwise let straight in. An admin who actually wants
// the account re-enables it and sets a password explicitly.
func adoptIssuedCertUsers(db *gorm.DB, easyRsaDir string, knownNames map[string]bool) []*model.OpenVPNUser {
	issuedPattern := filepath.Join(easyRsaDir, "pki", "issued", "*.crt")
	certs, _ := filepath.Glob(issuedPattern)
	var adopted []*model.OpenVPNUser
	for _, crt := range certs {
		name := strings.TrimSuffix(filepath.Base(crt), ".crt")
		if name == "server" {
			continue
		}
		if knownNames[name] {
			continue
		}
		newUser := &model.OpenVPNUser{
			Name:       name,
			Enable:     false,
			TotalGB:    0,
			ExpiryTime: 0,
			LimitIP:    0,
			Scope:      model.VpnScopeModule,
		}
		if err := db.Create(newUser).Error; err != nil {
			continue
		}
		// The model's enable column defaults to true and GORM treats
		// a false field as "unset" on Create, so the insert above
		// lands ENABLED — force the row disabled explicitly; the
		// persisted state is the whole point of this helper.
		if err := db.Model(newUser).Update("enable", false).Error; err != nil {
			continue
		}
		newUser.Enable = false
		knownNames[name] = true
		adopted = append(adopted, newUser)
	}
	return adopted
}

func (s *OpenVPNService) getStatus(inboundRef string, scopes ...OpenVPNAccessScope) (*OpenVPNStatus, error) {
	s.lock.Lock()
	defer s.lock.Unlock()

	scope := OpenVPNAccessScope{Mode: 2, IsOwner: true}
	if len(scopes) > 0 {
		scope = scopes[0]
	}

	// This status serves the legacy MODULE surface: everything in it —
	// the inbound list, the resolved ?inbound= view, the client list,
	// the session poll — is restricted to the module scope. The unified
	// surfaces have their own endpoints and never read this payload's
	// OpenVPN data. Make sure the module side owns a default inbound
	// before describing it.
	if database.GetDB() != nil {
		_, _ = s.ensureModuleDefaultInbound()
	}

	// Resolve the optional inbound scope ("" keeps the whole-module
	// view, aggregated across the module scope's inbounds).
	var scopedIB *model.VpnInbound
	if inboundRef != "" && database.GetDB() != nil {
		if ib, err := NewVpnInboundService().ResolveInboundByRefScoped(model.VpnInboundKindOpenVPN, inboundRef, model.VpnScopeModule); err == nil {
			scopedIB = ib
		}
	}
	allInbounds := s.listOpenVPNInboundsScoped(model.VpnScopeModule)
	if allInbounds == nil {
		allInbounds = []model.VpnInbound{}
	}

	status := &OpenVPNStatus{
		Installed:          false,
		Running:            false,
		Port:               1194,
		Proto:              "tcp",
		Subnet:             "10.8.0.0/24",
		DirectIP:           detectServerIP(),
		IranIP:             getIranTunnelIP(),
		SubscriptionDomain: GetOpenVPNSubDomain(),
		ConnectedClients:   []OpenVPNConnectedClient{},
		Clients:            []OpenVPNClientInfo{},
		AdminStats:         []OpenVPNAdminUsage{},
		Inbounds:           allInbounds,
	}

	hasOpenvpn := false
	if _, err := exec.LookPath("openvpn"); err == nil {
		hasOpenvpn = true
	} else if _, err := os.Stat("/usr/sbin/openvpn"); err == nil {
		hasOpenvpn = true
	}

	// The separate module does not require the legacy Inbounds daemon's
	// server.conf or server certificate. The shared PKI is enough to render
	// its own config and certificate on an explicit start.
	status.Installed = hasOpenvpn && openVPNStackReady()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	units := allInbounds
	if scopedIB != nil {
		units = []model.VpnInbound{*scopedIB}
	}
	for i := range units {
		if !units[i].Enable {
			continue
		}
		unitName := ovpnInboundRuntime(&units[i]).Unit + ".service"
		out, err := exec.CommandContext(ctx, "systemctl", "is-active", unitName).Output()
		if err == nil && strings.TrimSpace(string(out)) == "active" {
			status.Running = true
			break
		}
	}
	confPath := defaultServerConf
	if _, err := os.Stat(confPath); os.IsNotExist(err) {
		confPath = "/etc/openvpn/server.conf"
	}
	if data, err := os.ReadFile(confPath); err == nil {
		lines := strings.Split(string(data), "\n")
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "port ") {
				parts := strings.Fields(line)
				if len(parts) >= 2 {
					if p, err := strconv.Atoi(parts[1]); err == nil {
						status.Port = p
					}
				}
			} else if strings.HasPrefix(line, "proto ") {
				parts := strings.Fields(line)
				if len(parts) >= 2 {
					status.Proto = strings.TrimPrefix(parts[1], "tcp-server")
					if status.Proto == "" {
						status.Proto = "tcp"
					}
				}
			}
		}
	}

	savedHost := getOpenVPNSetting("openvpn_remote_host", "")
	savedPortStr := getOpenVPNSetting("openvpn_remote_port", "")
	savedPort, _ := strconv.Atoi(savedPortStr)

	if savedHost == "" {
		if status.IranIP != "" {
			savedHost = status.IranIP
		} else {
			savedHost = status.DirectIP
		}
		_ = setOpenVPNSetting("openvpn_remote_host", savedHost)
	}

	if savedPort <= 0 {
		savedPort = status.Port
		if savedPort <= 0 {
			savedPort = 1194
		}
		_ = setOpenVPNSetting("openvpn_remote_port", strconv.Itoa(savedPort))
	}

	status.RemoteHost = savedHost
	status.RemotePort = savedPort

	// The module default inbound's own endpoint wins over the legacy
	// settings: an admin who set the public remote (host/port) on the
	// inbound row — e.g. an Iran entry forwarded on a different port
	// than the daemon listens on — expects status and generated
	// profiles to advertise THAT endpoint. The settings table is only
	// the fallback for installs with no default inbound row.
	if def := s.defaultOpenVPNInboundForScope(model.VpnScopeModule); def != nil {
		if def.RemoteHost != "" {
			status.RemoteHost = def.RemoteHost
		}
		if rp := def.PublicRemotePort(); rp > 0 {
			status.RemotePort = rp
		}
	}

	// A scoped view describes the resolved inbound's own endpoint.
	if scopedIB != nil {
		if scopedIB.Port > 0 {
			status.Port = scopedIB.Port
		}
		if scopedIB.Proto != "" {
			status.Proto = scopedIB.Proto
		}
		if scopedIB.Subnet != "" {
			status.Subnet = scopedIB.Subnet
		}
		if scopedIB.RemoteHost != "" {
			status.RemoteHost = scopedIB.RemoteHost
		}
		if rp := scopedIB.PublicRemotePort(); rp > 0 {
			status.RemotePort = rp
		}
	}

	// Read live sessions via the management socket(s) and sync deltas
	// to DB: only the scoped inbound's socket when scoped, otherwise
	// every inbound aggregated in a single delta pass. A scoped view
	// is always a partial snapshot, and so is an aggregate poll where
	// a daemon failed to answer: both are applied WITHOUT pruning, so
	// viewing one inbound's status (or a daemon being briefly down)
	// can never wipe the other inbounds' session rows — wiping them
	// re-credited their full counters on the next poll.
	var liveSessions []OpenVPNLiveSession
	if scopedIB != nil {
		liveSessions, _ = s.QueryManagementSessionsFor(ovpnInboundRuntime(scopedIB).MgmtAddr)
		_ = s.ApplyLiveSessionDeltasPartial(liveSessions)
	} else {
		// Module-scope sockets only, and always applied WITHOUT
		// pruning: this surface's snapshot covers only its own scope,
		// so it must never wipe the inbound scope's session rows (the
		// periodic traffic job prunes, with whole-deployment coverage).
		liveSessions, _ = pollInboundSessions(s.mgmtAddrsForScope(model.VpnScopeModule), s.QueryManagementSessionsFor)
		_ = s.ApplyLiveSessionDeltasPartial(liveSessions)
	}

	var sessionsByCN = make(map[string][]OpenVPNLiveSession)
	for _, sess := range liveSessions {
		key := strings.ToLower(strings.TrimSpace(sess.CommonName))
		if key != "" {
			sessionsByCN[key] = append(sessionsByCN[key], sess)
		}
		status.ConnectedClients = append(status.ConnectedClients, OpenVPNConnectedClient{
			CommonName:     sess.CommonName,
			RealAddress:    sess.RealAddress,
			BytesReceived:  FormatBytes(sess.BytesReceived),
			BytesSent:      FormatBytes(sess.BytesSent),
			ConnectedSince: sess.ConnectedSince,
		})
	}
	status.OnlineClients = len(sessionsByCN)

	// Fetch DB records — module scope only. The user map keeps the
	// module rows; name-existence for cert adoption is checked across
	// ALL scopes below, so the module surface never adopts (or
	// duplicates) a user the inbound surface already owns.
	db := database.GetDB()
	var allUsers []*model.OpenVPNUser
	_ = db.Find(&allUsers).Error
	var dbUsers []*model.OpenVPNUser
	var userMap = make(map[string]*model.OpenVPNUser)
	anyScopeNames := make(map[string]bool)
	for _, u := range allUsers {
		anyScopeNames[u.Name] = true
		if u.EffectiveScope() != model.VpnScopeModule {
			continue
		}
		userMap[u.Name] = u
		dbUsers = append(dbUsers, u)
	}

	// Also discover any physical certs created via easyrsa that are
	// not yet in DB (adopted DISABLED — see adoptIssuedCertUsers).
	for _, adoptedUser := range adoptIssuedCertUsers(db, defaultEasyRsaDir, anyScopeNames) {
		userMap[adoptedUser.Name] = adoptedUser
		dbUsers = append(dbUsers, adoptedUser)
	}

	nowMs := time.Now().UnixMilli()

	adminNameMap := make(map[int]string)
	adminRoleMap := make(map[int]string)
	var allAdmins []model.User
	_ = db.Find(&allAdmins).Error
	var allRoles []model.AdminRole
	_ = db.Find(&allRoles).Error
	roleNameMap := make(map[int]string)
	for _, r := range allRoles {
		roleNameMap[r.Id] = r.Name
	}
	adminLimitExceededMap := make(map[int]bool)
	for _, a := range allAdmins {
		adminNameMap[a.Id] = a.Username
		adminRoleMap[a.Id] = roleNameMap[a.RoleId]
		if a.DataLimit > 0 && a.UsedBytes >= a.DataLimit {
			adminLimitExceededMap[a.Id] = true
		}
	}

	type adminUsageAgg struct {
		clientCount int
		onlineCount int
		totalUp     int64
		totalDown   int64
	}
	adminAggs := make(map[int]*adminUsageAgg)
	for _, a := range allAdmins {
		adminAggs[a.Id] = &adminUsageAgg{}
	}

	// Build full client info list
	for _, u := range dbUsers {
		createdAt := ""
		crtFile := filepath.Join(defaultEasyRsaDir, "pki", "issued", u.Name+".crt")
		if info, err := os.Stat(crtFile); err == nil {
			createdAt = info.ModTime().Format("2006-01-02 15:04")
		} else if u.CreatedAt > 0 {
			createdAt = time.UnixMilli(u.CreatedAt).Format("2006-01-02 15:04")
		}

		nameKey := strings.ToLower(strings.TrimSpace(u.Name))
		sessList := sessionsByCN[nameKey]
		isConnected := len(sessList) > 0
		var connectedIPs []string
		since := ""
		for _, sess := range sessList {
			connectedIPs = append(connectedIPs, sess.RealAddress)
			if since == "" {
				since = sess.ConnectedSince
			}
		}

		totalUsed := u.Up + u.Down
		isExpired := u.ExpiryTime > 0 && nowMs >= u.ExpiryTime
		isTrafficExceeded := (u.TotalGB > 0 && totalUsed >= (u.TotalGB*1024*1024*1024)) ||
			(u.OwnerAdminId > 0 && adminLimitExceededMap[u.OwnerAdminId])

		limitStr := "نامحدود"
		var percent float64 = 0
		if u.TotalGB > 0 {
			limitStr = fmt.Sprintf("%d GB", u.TotalGB)
			percent = (float64(totalUsed) / float64(u.TotalGB*1024*1024*1024)) * 100
			if percent > 100 {
				percent = 100
			}
		}

		// Update admin stats aggregator
		agg, exists := adminAggs[u.OwnerAdminId]
		if !exists {
			agg = &adminUsageAgg{}
			adminAggs[u.OwnerAdminId] = agg
		}
		agg.clientCount++
		if isConnected {
			agg.onlineCount++
		}
		agg.totalUp += u.Up
		agg.totalDown += u.Down

		// Scope check: an admin with ScopeOwn only sees their own clients
		if !scope.IsOwner && scope.Mode != 2 {
			if scope.Mode == 0 || u.OwnerAdminId != scope.AdminID {
				continue
			}
		}

		if u.SubId == "" {
			u.SubId = RandomOpenVPNSubId()
			_ = db.Model(&u).Update("sub_id", u.SubId)
		}
		subUrl := s.BuildClientSubUrl(u.SubId)

		clientInfo := OpenVPNClientInfo{
			Name:               u.Name,
			Password:           u.Password,
			Enable:             u.Enable,
			TotalGB:            u.TotalGB,
			ExpiryTime:         u.ExpiryTime,
			LimitIP:            u.LimitIP,
			Up:                 u.Up,
			Down:               u.Down,
			TotalUsed:          totalUsed,
			TrafficUsedStr:     FormatBytes(totalUsed),
			TrafficLimitStr:    limitStr,
			TrafficPercent:     percent,
			CreatedAt:          createdAt,
			IsConnected:        isConnected,
			ConnectedIPs:       connectedIPs,
			CurrentConnections: len(connectedIPs),
			Since:              since,
			IsExpired:          isExpired,
			IsTrafficExceeded:  isTrafficExceeded,
			OwnerAdminId:       u.OwnerAdminId,
			OwnerAdminUsername: adminNameMap[u.OwnerAdminId],
			SubId:              u.SubId,
			SubUrl:             subUrl,
			InboundIds:         u.InboundIds,
			StaticIp:           u.StaticIp,
		}

		status.Clients = append(status.Clients, clientInfo)
	}

	// Populate AdminStats
	for _, a := range allAdmins {
		if !scope.IsOwner && scope.Mode != 2 && a.Id != scope.AdminID {
			continue
		}
		agg := adminAggs[a.Id]
		if agg == nil {
			agg = &adminUsageAgg{}
		}
		totalUsed := agg.totalUp + agg.totalDown
		limitStr := "نامحدود"
		var percent float64 = 0
		if a.DataLimit > 0 {
			limitStr = FormatBytes(a.DataLimit)
			percent = (float64(a.UsedBytes) / float64(a.DataLimit)) * 100
			if percent > 100 {
				percent = 100
			}
		}

		status.AdminStats = append(status.AdminStats, OpenVPNAdminUsage{
			AdminID:        a.Id,
			Username:       a.Username,
			RoleName:       adminRoleMap[a.Id],
			ClientCount:    agg.clientCount,
			OnlineCount:    agg.onlineCount,
			TotalUp:        agg.totalUp,
			TotalDown:      agg.totalDown,
			TotalUsed:      totalUsed,
			TrafficUsedStr: FormatBytes(totalUsed),
			DataLimit:      a.DataLimit,
			DataLimitStr:   limitStr,
			UsagePercent:   percent,
			IsLimited:      a.DataLimit > 0 && a.UsedBytes >= a.DataLimit,
			Status:         a.Status,
		})
	}

	onlinePermitted := 0
	var overallUp int64
	var overallDown int64
	for _, c := range status.Clients {
		if c.IsConnected {
			onlinePermitted++
		}
		overallUp += c.Up
		overallDown += c.Down
	}
	overallUsed := overallUp + overallDown
	status.TotalClients = len(status.Clients)
	status.OnlineClients = onlinePermitted
	status.TotalUp = overallUp
	status.TotalDown = overallDown
	status.TotalUsed = overallUsed
	status.TotalUsedStr = FormatBytes(overallUsed)
	status.TotalUpStr = FormatBytes(overallUp)
	status.TotalDownStr = FormatBytes(overallDown)
	return status, nil
}

// CanManageClient verifies if the acting scope permits mutating/viewing this client.
func (s *OpenVPNService) CanManageClient(scope OpenVPNAccessScope, name string) error {
	if scope.IsOwner || scope.Mode == 2 {
		return nil
	}
	if scope.Mode == 0 {
		return errors.New("شما اجازه دسترسی به کلاینت‌های OpenVPN را ندارید")
	}
	db := database.GetDB()
	var user model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("کلاینت '%s' یافت نشد", name)
	}
	// The module surface manages MODULE-scope clients only; an
	// inbound-scope client of the same name is not theirs to touch.
	if user.EffectiveScope() != model.VpnScopeModule {
		return fmt.Errorf("کلاینت '%s' یافت نشد", name)
	}
	if user.OwnerAdminId != scope.AdminID {
		return errors.New("شما فقط مجاز به مدیریت کلاینت‌های اختصاصی خود هستید")
	}
	return nil
}

// AddClient builds a new client certificate using Easy-RSA and saves limits to DB.
func (s *OpenVPNService) AddClient(name string, password string, totalGB int64, expiryTime int64, limitIP int, ownerAdminId ...int) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	password = strings.TrimSpace(password)
	if !validClientNameRegexp.MatchString(name) {
		return fmt.Errorf("invalid client name '%s' (only letters, numbers, dash and underscore allowed, max 32 chars)", name)
	}
	if name == "server" {
		return fmt.Errorf("client name 'server' is reserved")
	}

	db := database.GetDB()
	var count int64
	db.Model(&model.OpenVPNUser{}).Where("name = ?", name).Count(&count)
	if count > 0 {
		return fmt.Errorf("client '%s' already exists in database", name)
	}

	if err := s.requireOpenVPNStackLocked(); err != nil {
		return err
	}

	crtFile := filepath.Join(defaultEasyRsaDir, "pki", "issued", name+".crt")
	if _, err := os.Stat(crtFile); err == nil {
		return fmt.Errorf("client '%s' already exists in certificates", name)
	}

	if err := s.issueClientCert(name); err != nil {
		return err
	}

	uOwner := 0
	if len(ownerAdminId) > 0 {
		uOwner = ownerAdminId[0]
	}
	if uOwner > 0 {
		var adminUser model.User
		if err := db.Where("id = ?", uOwner).First(&adminUser).Error; err == nil {
			if adminUser.DataLimit > 0 && adminUser.UsedBytes >= adminUser.DataLimit {
				return errors.New("سهمیه ترافیک مجاز این ادمین به پایان رسیده است و امکان ساخت کلاینت جدید وجود ندارد")
			}
		}
	}

	if _, err := os.Stat(crtFile); err != nil {
		return fmt.Errorf("certificate was not generated: %v", err)
	}

	// Module-surface create: the row belongs to the MODULE scope and
	// the module side's default inbound must exist for its entitlement
	// to resolve against. (Name uniqueness above stays global on
	// purpose: client certificates live in the one shared PKI, keyed
	// by name, so a name can only ever have one row.)
	if _, err := s.ensureModuleDefaultInbound(); err != nil {
		return err
	}
	user := &model.OpenVPNUser{
		Name:         name,
		Password:     password,
		Enable:       true,
		TotalGB:      totalGB,
		ExpiryTime:   expiryTime,
		LimitIP:      limitIP,
		OwnerAdminId: uOwner,
		SubId:        RandomOpenVPNSubId(),
		Scope:        model.VpnScopeModule,
		// An explicitly empty password on a fresh create is the
		// caller's certificate-only choice (fixed13): the certificate
		// issued above is the sole credential. (Cert adoption never
		// passes through here — adoptIssuedCertUsers writes its
		// disabled rows directly and keeps CertOnly=false.)
		CertOnly: password == "",
	}
	if err := db.Create(user).Error; err != nil {
		return fmt.Errorf("client cert created but failed to save to database: %w", err)
	}
	// Fresh user: baseline the entitled set at zero so the inbounds
	// count everything this user does from now on.
	initVpnUserBaselines(vpnBaselineUserOpenVPN, model.VpnScopeModule, user.Name, user.InboundIds)

	return nil
}

// SanitizeOpenVPNClientName transforms an email/username to a safe, valid OpenVPN CN (1-32 chars, [a-zA-Z0-9_-]).
func SanitizeOpenVPNClientName(email, subId string) string {
	clean := strings.ToLower(strings.TrimSpace(email))
	var sb strings.Builder
	for _, r := range clean {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			sb.WriteRune(r)
		} else if r == '@' || r == '.' || r == '+' {
			sb.WriteRune('_')
		}
	}
	res := sb.String()
	res = strings.Trim(res, "_-")
	if len(res) == 0 || len(res) > 32 || !validClientNameRegexp.MatchString(res) || res == "server" {
		if subId != "" && len(subId) >= 8 {
			cleanSub := regexp.MustCompile(`[^a-zA-Z0-9]`).ReplaceAllString(subId, "")
			if len(cleanSub) > 16 {
				cleanSub = cleanSub[:16]
			}
			res = "u_" + cleanSub
		} else {
			res = "u_" + RandomOpenVPNSubId()[:8]
		}
	}
	if len(res) > 32 {
		res = res[:32]
	}
	return res
}

func (s *OpenVPNService) AddClientWithSub(name string, password string, totalGB int64, expiryTime int64, limitIP int, subId string, email string, ownerAdminId ...int) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	password = strings.TrimSpace(password)
	db := database.GetDB()

	// Check if user already exists in DB by sub_id, email, or name.
	// This is the UNIFIED surface's create: only an INBOUND-scope row
	// may be refreshed here — a module-scope row with the same identity
	// belongs to the legacy module section and is never adopted or
	// mutated from this side.
	var existing model.OpenVPNUser
	found := false
	lookupInbound := func(query string, arg string) bool {
		var candidate model.OpenVPNUser
		if db.Where(query, arg).First(&candidate).Error == nil && candidate.Id > 0 &&
			candidate.EffectiveScope() == model.VpnScopeInbound {
			existing = candidate
			return true
		}
		return false
	}
	if subId != "" && lookupInbound("sub_id = ?", subId) {
		found = true
	} else if email != "" && lookupInbound("email = ?", email) {
		found = true
	} else if name != "" && lookupInbound("name = ?", name) {
		found = true
	}

	if found {
		existing.Enable = true
		existing.TotalGB = totalGB
		existing.ExpiryTime = expiryTime
		if password != "" {
			existing.Password = password
			// An explicit new password is a username+password
			// credential: the row leaves certificate-only mode.
			existing.CertOnly = false
		}
		if subId != "" {
			existing.SubId = subId
		}
		if email != "" {
			existing.Email = email
		}
		_ = setClientBlockedForUser(&existing, false)
		return db.Save(&existing).Error
	}

	if !validClientNameRegexp.MatchString(name) {
		name = SanitizeOpenVPNClientName(name, subId)
	}
	if name == "server" {
		name = "u_" + RandomOpenVPNSubId()[:8]
	}

	// Make sure name is unique in DB
	var nameCount int64
	db.Model(&model.OpenVPNUser{}).Where("name = ?", name).Count(&nameCount)
	if nameCount > 0 {
		prefix := name
		if len(prefix) > 24 {
			prefix = prefix[:24]
		}
		suffix := RandomOpenVPNSubId()[:6]
		if subId != "" && len(subId) >= 6 {
			suffix = subId[:6]
		}
		name = SanitizeOpenVPNClientName(prefix+"_"+suffix, subId)
	}

	if err := s.requireOpenVPNStackLocked(); err != nil {
		return err
	}

	crtFile := filepath.Join(defaultEasyRsaDir, "pki", "issued", name+".crt")
	if _, err := os.Stat(crtFile); err != nil {
		if err := s.issueClientCert(name); err != nil {
			return err
		}
	}

	uOwner := 0
	if len(ownerAdminId) > 0 {
		uOwner = ownerAdminId[0]
	}

	finalSubId := subId
	if finalSubId == "" {
		finalSubId = RandomOpenVPNSubId()
	}

	user := &model.OpenVPNUser{
		Name:         name,
		Password:     password,
		Enable:       true,
		TotalGB:      totalGB,
		ExpiryTime:   expiryTime,
		LimitIP:      limitIP,
		OwnerAdminId: uOwner,
		SubId:        finalSubId,
		Email:        email,
		Scope:        model.VpnScopeInbound,
		// Fresh row with an explicitly empty password: the caller's
		// certificate-only choice (fixed13). Callers that want
		// username+password auth always supply a password (the legacy
		// EnableOpenVPN path generates one itself).
		CertOnly: password == "",
	}
	if err := createLinkedVPNUser(db, user, subId); err != nil {
		return fmt.Errorf("failed to save openvpn user to database: %w", err)
	}
	// Fresh user: baseline the entitled set at zero.
	initVpnUserBaselines(vpnBaselineUserOpenVPN, model.VpnScopeInbound, user.Name, user.InboundIds)

	_ = setClientBlockedForUser(user, !user.Enable)
	return nil
}

func (s *OpenVPNService) DeleteClientBySubOrEmail(subId string, email string) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	db := database.GetDB()
	var users []model.OpenVPNUser
	if subId != "" {
		db.Where("sub_id = ?", subId).Find(&users)
	}
	if len(users) == 0 && email != "" {
		db.Where("email = ? OR name = ?", email, email).Find(&users)
	}

	for _, user := range users {
		// Identity-addressed deletes belong to the unified surface:
		// module-scope rows are never deleted through this path.
		if user.EffectiveScope() != model.VpnScopeInbound {
			continue
		}
		db.Delete(&user)
		ccdPath := filepath.Join("/etc/openvpn/ccd", user.Name)
		_ = os.Remove(ccdPath)
		removeOpenVPNClientCertFiles(user.Name)
	}
	return nil
}

// UpdateClient updates limits and enable status of an OpenVPN client.
func (s *OpenVPNService) UpdateClient(name string, password string, totalGB int64, expiryTime int64, limitIP int, enable bool) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	password = strings.TrimSpace(password)
	db := database.GetDB()
	var user model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&user).Error; err != nil {
		return fmt.Errorf("client '%s' not found", name)
	}

	if password != "" {
		user.Password = password
	}

	if enable && user.OwnerAdminId > 0 {
		var adminUser model.User
		if err := db.Where("id = ?", user.OwnerAdminId).First(&adminUser).Error; err == nil {
			if adminUser.DataLimit > 0 && adminUser.UsedBytes >= adminUser.DataLimit {
				return errors.New("سهمیه ترافیک مجاز این ادمین به پایان رسیده است و امکان فعال‌سازی کلاینت وجود ندارد")
			}
		}
	}

	// Re-read the row so the save below cannot clobber traffic
	// counters the periodic job committed since the load above (the
	// old inline code re-read after its SyncTraffic pre-read for the
	// same reason), then re-apply the submitted password.
	_ = db.Where("name = ?", name).First(&user)
	if password != "" {
		user.Password = password
		// Setting a password is an explicit username+password
		// credential: the row leaves certificate-only mode.
		user.CertOnly = false
	}

	user.TotalGB = totalGB
	user.ExpiryTime = expiryTime
	user.LimitIP = limitIP
	user.Enable = enable

	if err := db.Save(&user).Error; err != nil {
		return err
	}

	// Everything past the save is daemon convergence, and none of it
	// runs inline anymore: the old code committed pending session
	// bytes (SyncTraffic — a poll of every inbound's management
	// socket), rewrote the client's CCD block state and kicked live
	// sessions before returning, so on a host with a dead daemon each
	// of those polls burned its full dial+read deadline and the save
	// blew the HTTP write timeout even though the row had landed.
	// The durable client-sync queue performs the same convergence
	// asynchronously: its CCD pass recomputes this client's block
	// state from the saved row (openVPNUserBlocked covers disabled /
	// expired / over-quota — plus the owning-admin limit and the
	// combined cross-module block, a superset of the predicate the
	// inline code applied) and kicks a blocked client that is still
	// online; its device-limit pass applies a lowered LimitIP to live
	// sessions. Traffic deltas keep flowing through the periodic
	// OpenVPN job, as they did between edits before.
	return EnqueueOpenVPNClientSync(name)
}

// SetClientCertOnly switches an existing row's OpenVPN auth mode
// (fixed13): certOnly=true marks the row certificate-only and clears
// the stored password (the certificate is the sole credential);
// certOnly=false only clears the marker — the caller supplies the new
// password through UpdateClient. Mode is written explicitly here and
// at create time; it is never inferred from the stored password.
func (s *OpenVPNService) SetClientCertOnly(name string, certOnly bool) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	updates := map[string]any{"cert_only": certOnly}
	if certOnly {
		updates["password"] = ""
	}
	res := db.Model(&model.OpenVPNUser{}).Where("name = ?", name).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("client '%s' not found", name)
	}
	return nil
}

// ResetClientTraffic resets cumulative traffic (up & down) for a client.
func (s *OpenVPNService) ResetClientTraffic(name string) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	db := database.GetDB()

	_ = s.SyncTraffic()

	if err := db.Model(&model.OpenVPNUser{}).Where("name = ?", name).Updates(map[string]any{
		"up":   0,
		"down": 0,
	}).Error; err != nil {
		return err
	}

	{
		for _, sess := range s.aggregateSessions() {
			if strings.EqualFold(sess.CommonName, name) {
				realAddr := strings.TrimSpace(sess.RealAddress)
				realIp := realAddr
				realPort := ""
				if idx := strings.LastIndex(realAddr, ":"); idx != -1 {
					realIp = realAddr[:idx]
					realPort = realAddr[idx+1:]
				}
				_ = db.Model(&model.OpenVPNSession{}).
					Where("LOWER(name) = ? AND real_ip = ? AND real_port = ?", strings.ToLower(name), realIp, realPort).
					Updates(map[string]any{
						"last_rx": sess.BytesReceived,
						"last_tx": sess.BytesSent,
					}).Error
			}
		}
	}

	var u model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&u).Error; err == nil {
		nowMs := time.Now().UnixMilli()
		isExpired := u.ExpiryTime > 0 && nowMs >= u.ExpiryTime
		if u.Enable && !isExpired {
			_ = setClientBlocked(name, false)
		}
	}

	return nil
}

// removeOpenVPNClientCertFiles deletes a client's easy-rsa material
// (issued certificate, private key, request, inline file) directly
// from the panel process. It is the deletion guarantee behind
// DeleteClient: the privileged revoke script is best-effort, but the
// status endpoint's cert adoption (adoptIssuedCertUsers) resurrects a
// module-scope user row for any issued certificate that still exists
// on disk, so the files must go even when the shell path cannot run.
func removeOpenVPNClientCertFiles(name string) {
	for _, rel := range []string{
		filepath.Join("pki", "issued", name+".crt"),
		filepath.Join("pki", "private", name+".key"),
		filepath.Join("pki", "reqs", name+".req"),
		filepath.Join("pki", "inline", name+".inline"),
	} {
		_ = os.Remove(filepath.Join(defaultEasyRsaDir, rel))
	}
}

// DeleteClient deletes a client from the DB and removes its
// certificate material; the revocation itself is queued. Inline, this
// does ONLY the two things that must be atomic with the delete: the
// DB rows go, and the cert files go (removeOpenVPNClientCertFiles is
// the anti-resurrection guarantee — any issued certificate left on
// disk is re-adopted as a fresh module-scope user row by the next
// GetStatus). Everything privileged or polling — the session kick,
// the easy-rsa revoke script, the CRL regeneration — moves to the
// durable client-sync queue (EnqueueOpenVPNClientRevoke): on a host
// with a degraded systemd/dbus the revoke script alone could burn a
// minute of context per attempt, which hung the delete request long
// past the HTTP write timeout even though the row had been deleted.
// A failed enqueue is returned (not hidden): without the queued task
// the revoked certificate would never reach the CRL, and a retry of
// this delete is safe — every step above is idempotent.
func (s *OpenVPNService) DeleteClient(name string) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	name = strings.TrimSpace(name)
	if !validClientNameRegexp.MatchString(name) || name == "server" {
		return fmt.Errorf("invalid client name")
	}

	db := database.GetDB()
	_ = db.Where("LOWER(name) = ?", strings.ToLower(name)).Delete(&model.OpenVPNSession{}).Error
	if err := db.Where("name = ?", name).Delete(&model.OpenVPNUser{}).Error; err != nil {
		return fmt.Errorf("failed to delete client from database: %w", err)
	}
	removeOpenVPNClientCertFiles(name)

	return EnqueueOpenVPNClientRevoke(name)
}

func openVPNAuthPassBlock(username, password string, inlineAuth bool) string {
	if !inlineAuth {
		return "auth-user-pass\n"
	}
	if password == "" {
		password = "nopassword"
	}
	return fmt.Sprintf("auth-user-pass\n<auth-user-pass>\n%s\n%s\n</auth-user-pass>\n", username, password)
}

// GetClientConfig returns the complete .ovpn profile content for the client.
func (s *OpenVPNService) GetClientConfig(name string, remoteIP string, remotePort int, inlineAuth bool) (string, error) {
	name = strings.TrimSpace(name)
	if !validClientNameRegexp.MatchString(name) || name == "server" {
		return "", fmt.Errorf("invalid client name")
	}

	db := database.GetDB()
	var user model.OpenVPNUser
	_ = db.Where("name = ?", name).First(&user)

	// Endpoint resolution mirrors openVPNInboundRemote for the
	// default inbound of the user's own scope: attached Host override
	// → inbound RemoteHost/RemotePort → legacy module settings →
	// detected IP/1194. The inbound row must win over the settings
	// table: when the public entry is forwarded on a different port
	// than the daemon listens on (Iran entry 8443 → daemon 1194),
	// the row carries 8443 while the legacy setting still says 1194,
	// and a profile generated from the setting alone points at a
	// filtered port and never connects.
	if user.Id > 0 {
		if def := s.defaultOpenVPNInboundForScope(user.EffectiveScope()); def != nil {
			host, port, _ := openVPNInboundRemote(def)
			if remoteIP == "" {
				remoteIP = host
			}
			if remotePort <= 0 {
				remotePort = port
			}
		}
	}
	if remoteIP == "" {
		remoteIP = getOpenVPNSetting("openvpn_remote_host", detectServerIP())
	}
	if remotePort <= 0 {
		savedPort, _ := strconv.Atoi(getOpenVPNSetting("openvpn_remote_port", "1194"))
		if savedPort <= 0 {
			savedPort = 1194
		}
		remotePort = savedPort
	}

	caData, cleanCert, keyData, err := readClientCertMaterial(name)
	if err != nil {
		return "", err
	}

	// Certificate-only users get NO auth-user-pass at all: their
	// certificate (embedded below) is the sole credential.
	authPassBlock := ""
	if !user.CertOnly {
		authPassBlock = openVPNAuthPassBlock(user.Name, user.Password, inlineAuth)
	}

	proto := getOpenVPNSetting("openvpn_proto", "tcp")
	if proto != "udp" && proto != "tcp" {
		proto = "tcp"
	}

	return buildClientProfile(proto, remoteIP, remotePort, authPassBlock, caData, cleanCert, keyData, ""), nil
}

// GetGenericClientConfig returns a generic .ovpn profile template that authenticates via username and password.
func (s *OpenVPNService) GetGenericClientConfig(remoteIP string, remotePort int) (string, error) {
	// Same endpoint rule as GetClientConfig: the module default
	// inbound's public remote wins over the legacy settings.
	if def := s.defaultOpenVPNInbound(); def != nil {
		host, port, _ := openVPNInboundRemote(def)
		if remoteIP == "" {
			remoteIP = host
		}
		if remotePort <= 0 {
			remotePort = port
		}
	}
	if remoteIP == "" {
		remoteIP = getOpenVPNSetting("openvpn_remote_host", detectServerIP())
	}
	if remotePort <= 0 {
		savedPort, _ := strconv.Atoi(getOpenVPNSetting("openvpn_remote_port", "1194"))
		if savedPort <= 0 {
			savedPort = 1194
		}
		remotePort = savedPort
	}

	caPath := filepath.Join(defaultServerDir, "ca.crt")
	if _, err := os.Stat(caPath); os.IsNotExist(err) {
		caPath = filepath.Join(defaultEasyRsaDir, "pki", "ca.crt")
	}

	caData, err := os.ReadFile(caPath)
	if err != nil {
		return "", fmt.Errorf("failed to read ca.crt: %w", err)
	}

	proto := getOpenVPNSetting("openvpn_proto", "tcp")
	if proto != "udp" && proto != "tcp" {
		proto = "tcp"
	}

	ovpn := fmt.Sprintf(`client
dev tun
proto %s
remote %s %d
resolv-retry infinite
nobind
persist-key
persist-tun
remote-cert-tls server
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
auth-user-pass
<ca>
%s
</ca>
`, proto, remoteIP, remotePort, strings.TrimSpace(string(caData)))

	return ovpn, nil
}

// BuildClientSubUrl builds the complete subscription URL for an OpenVPN user.
func (s *OpenVPNService) BuildClientSubUrl(subId string) string {
	if subId == "" {
		return ""
	}
	subURI := getOpenVPNSetting("subURI", "")
	if subURI == "" {
		// First check for OpenVPN-specific domain
		subDomain := GetOpenVPNSubDomain()
		subPort := getOpenVPNSetting("subPort", "2096")
		if subDomain == "" {
			// Fall back to generic subscription domain
			subDomain = getOpenVPNSetting("subDomain", "")
		}
		if subDomain != "" {
			subURI = fmt.Sprintf("https://%s:%s/sub/", subDomain, subPort)
		} else {
			serverIP := detectServerIP()
			subURI = fmt.Sprintf("https://%s:2096/sub/", serverIP)
		}
	}
	if !strings.HasSuffix(subURI, "/") {
		subURI += "/"
	}
	return subURI + subId
}

// FindUserBySubIdOrEmail finds an OpenVPN user by subscription ID or name/email.
func (s *OpenVPNService) FindUserBySubIdOrEmail(id string) (*model.OpenVPNUser, error) {
	var user model.OpenVPNUser
	db := database.GetDB()
	if err := db.Where("sub_id = ?", id).First(&user).Error; err == nil && user.Id > 0 {
		return &user, nil
	}
	if err := db.Where("name = ? OR email = ?", id, id).First(&user).Error; err == nil && user.Id > 0 {
		return &user, nil
	}
	return nil, errors.New("openvpn user not found")
}

// RestartService restarts the MODULE scope's OpenVPN daemons (the
// module page's restart action). The inbound scope's daemons — the
// legacy openvpn-server@server unit included — belong to the unified
// surface and are never started, stopped or restarted from here.
func (s *OpenVPNService) RestartService() error {
	s.lock.Lock()
	defer s.lock.Unlock()

	// Ensure the shared PKI exists BEFORE attempting restart.
	if err := s.requireOpenVPNStackLocked(); err != nil {
		return fmt.Errorf("failed to prepare OpenVPN configuration: %w", err)
	}
	def, err := s.ensureModuleDefaultInbound()
	if err != nil {
		return err
	}
	targets, err := openVPNModuleRestartTargets(def, s.listOpenVPNInbounds())
	if err != nil {
		return err
	}
	for _, ib := range targets {
		if inUse, reason := isPortInUseByInbounds(ib.Port); inUse {
			return errors.New(reason)
		}
	}

	var errs []error
	for i := range targets {
		ib := &targets[i]
		wasDisabled := !ib.Enable
		ib.Enable = true
		if err := s.restartModuleInbound(ib, wasDisabled); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// An explicit start may activate the module default if none are enabled;
// it must not take over a port or restart a daemon owned by Inbounds.
func openVPNModuleRestartTargets(def *model.VpnInbound, all []model.VpnInbound) ([]model.VpnInbound, error) {
	var targets []model.VpnInbound
	for _, ib := range all {
		if ib.EffectiveScope() == model.VpnScopeModule && ib.Enable {
			targets = append(targets, ib)
		}
	}
	if len(targets) == 0 {
		if def == nil || def.EffectiveScope() != model.VpnScopeModule {
			return nil, errors.New("no OpenVPN module inbound is configured")
		}
		targets = append(targets, *def)
	}
	for _, ib := range targets {
		for _, other := range all {
			if other.Id != ib.Id && other.Enable && other.Port == ib.Port && strings.EqualFold(other.Proto, ib.Proto) {
				return nil, fmt.Errorf("OpenVPN module port %d/%s is in use by %q; choose a different port in OpenVPN settings", ib.Port, ib.Proto, other.Name)
			}
		}
	}
	return targets, nil
}

func (s *OpenVPNService) restartModuleInbound(ib *model.VpnInbound, wasDisabled bool) error {
	unit := ovpnInboundRuntime(ib).Unit + ".service"
	probeCtx, probeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, statusErr := s.execPrivileged(probeCtx, "systemctl", "is-active", "--quiet", unit)
	probeCancel()
	if err := s.SyncOpenVPNInbound(ib); err != nil {
		if wasDisabled {
			ib.Enable = false
			_ = s.SyncOpenVPNInbound(ib)
		}
		return fmt.Errorf("failed to prepare and start %s: %w", unit, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if statusErr == nil {
		if _, err := s.execPrivileged(ctx, "systemctl", "restart", unit); err != nil {
			return fmt.Errorf("failed to restart %s: %w", unit, err)
		}
	}
	if _, err := s.execPrivileged(ctx, "systemctl", "is-active", "--quiet", unit); err != nil {
		if wasDisabled {
			ib.Enable = false
			_ = s.SyncOpenVPNInbound(ib)
		}
		return fmt.Errorf("%s is not active after startup: %w", unit, err)
	}
	if wasDisabled {
		if err := database.GetDB().Model(ib).Update("enable", true).Error; err != nil {
			ib.Enable = false
			_ = s.SyncOpenVPNInbound(ib)
			return fmt.Errorf("failed to save enabled module inbound: %w", err)
		}
	}
	return nil
}

// SaveSettings permanently stores endpoint and core port settings in DB and updates server.conf if port changed.
func (s *OpenVPNService) SaveSettings(remoteHost string, remotePort int, serverPort int) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	if serverPort > 0 && serverPort <= 65535 {
		if inUse, reason := isPortInUseByInbounds(serverPort); inUse {
			return errors.New(reason)
		}
	}

	remoteHost = strings.TrimSpace(remoteHost)
	if remoteHost != "" {
		if err := setOpenVPNSetting("openvpn_remote_host", remoteHost); err != nil {
			return fmt.Errorf("failed to save remote host: %w", err)
		}
	}

	if remotePort > 0 && remotePort <= 65535 {
		if err := setOpenVPNSetting("openvpn_remote_port", strconv.Itoa(remotePort)); err != nil {
			return fmt.Errorf("failed to save remote port: %w", err)
		}
	}

	// Keep the module default inbound's public remote in step with
	// the settings saved here, so the two endpoint sources can never
	// diverge again (status/profiles read the inbound row first).
	if remoteHost != "" || (remotePort > 0 && remotePort <= 65535) {
		if def, err := s.ensureModuleDefaultInbound(); err == nil && def != nil {
			changed := false
			if remoteHost != "" && def.RemoteHost != remoteHost {
				def.RemoteHost = remoteHost
				changed = true
			}
			if remotePort > 0 && remotePort <= 65535 && def.RemotePort != remotePort {
				def.RemotePort = remotePort
				changed = true
			}
			if changed {
				if err := NewVpnInboundService().UpdateInbound(def); err != nil {
					return fmt.Errorf("failed to sync the module default inbound remote: %w", err)
				}
			}
		}
	}

	if serverPort > 0 && serverPort <= 65535 {
		if err := setOpenVPNSetting("openvpn_server_port", strconv.Itoa(serverPort)); err != nil {
			return fmt.Errorf("failed to save server port: %w", err)
		}
		// The port belongs to the MODULE scope's default inbound now:
		// move that row and re-render ITS daemon config. The legacy
		// server.conf belongs to the inbound scope and is never
		// rewritten from the module surface.
		if def, err := s.ensureModuleDefaultInbound(); err == nil && def != nil && def.Port != serverPort {
			def.Port = serverPort
			if err := NewVpnInboundService().UpdateInbound(def); err != nil {
				return fmt.Errorf("failed to move the module default inbound to port %d: %w", serverPort, err)
			}
			if def.Enable {
				if err := s.SyncOpenVPNInbound(def); err != nil {
					return fmt.Errorf("failed to re-sync the module default inbound: %w", err)
				}
			}
		}
	}

	return nil
}

// errOpenVPNStackNotInstalled is the ONE failure every OpenVPN client
// operation returns when the shared stack is absent. Installing or
// rebuilding the stack is an explicit, admin-triggered action (the
// OpenVPN page's install flow, queued via EnqueueOpenVPNInstall); a
// client add/update, a daemon restart or a profile render must never
// install packages or rebuild the CA as a side effect — on a host
// whose package/system layer is slow that turned a one-second client
// create into a minutes-long inline apt-get that then failed the whole
// attach, and a completed run would have rebuilt the shared CA and
// invalidated every existing client.
var errOpenVPNStackNotInstalled = errors.New("OpenVPN stack is not installed: the shared easy-rsa PKI was not found (missing " +
	"/etc/openvpn/easy-rsa/pki/ca.crt or /etc/openvpn/easy-rsa/pki/private/ca.key). " +
	"Install OpenVPN from the panel's OpenVPN page first; client operations never install it implicitly")

// openVPNStackReady reports whether the shared OpenVPN stack can serve
// CLIENT operations. Readiness is judged on what those operations
// actually need — the shared easy-rsa PKI (its CA certificate and key)
// plus a working issuance path (easy-rsa itself, or the openssl
// fallback in issueClientCert). It deliberately does NOT look at any
// daemon's server config or per-daemon certificate copies: on a
// multi-inbound host the per-daemon configs live next to the PKI
// (open.conf, open-udp.conf, mod-*.conf) and the legacy
// server/server.conf may legitimately not exist at all, while the PKI
// is complete — the old readiness check mistook exactly that state for
// "not installed" and ran a full reinstall inside every client create.
func openVPNStackReady() bool {
	if !fileExists(filepath.Join(defaultEasyRsaDir, "pki", "ca.crt")) {
		return false
	}
	if !fileExists(filepath.Join(defaultEasyRsaDir, "pki", "private", "ca.key")) {
		return false
	}
	if fileExists(filepath.Join(defaultEasyRsaDir, "easyrsa")) {
		return true
	}
	_, err := exec.LookPath("openssl")
	return err == nil
}

// requireOpenVPNStackLocked is the readiness gate for every operation
// that issues or revokes certificates (callers hold s.lock). It never
// installs anything: a missing PKI yields errOpenVPNStackNotInstalled.
func (s *OpenVPNService) requireOpenVPNStackLocked() error {
	if openVPNStackReady() {
		return nil
	}
	return errOpenVPNStackNotInstalled
}

// AutoInstallOpenVPN performs a one-click automated installation of OpenVPN and Easy-RSA on fresh servers.
//
// This is the ONLY path that installs packages or builds the shared
// CA, and it is reached exclusively from the explicit install flow:
// the OpenVPN page's install endpoint enqueues it on the durable VPN
// sync queue (EnqueueOpenVPNInstall) and the queue worker runs it
// here. Client operations never call it — they gate on
// requireOpenVPNStackLocked and fail with errOpenVPNStackNotInstalled
// when the stack is absent.
func (s *OpenVPNService) AutoInstallOpenVPN(port int, proto string) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.autoInstallOpenVPNInternal(port, proto)
}

func (s *OpenVPNService) autoInstallOpenVPNInternal(port int, proto string) error {
	if port <= 0 || port > 65535 {
		port = 1194
	}
	if inUse, reason := isPortInUseByInbounds(port); inUse {
		return errors.New(reason)
	}
	if proto == "" {
		proto = "tcp"
	}

	directIP := detectServerIP()
	iranIP := getIranTunnelIP()
	bypassRoutes := ""
	if directIP != "" && directIP != "127.0.0.1" {
		bypassRoutes += fmt.Sprintf("push \"route %s 255.255.255.255 net_gateway\"\n", directIP)
	}
	if iranIP != "" && iranIP != directIP {
		bypassRoutes += fmt.Sprintf("push \"route %s 255.255.255.255 net_gateway\"\n", iranIP)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	script := fmt.Sprintf(`
export DEBIAN_FRONTEND=noninteractive

# 1. Install required packages if missing
if ! command -v openvpn >/dev/null 2>&1 || ! command -v openssl >/dev/null 2>&1; then
    if command -v apt-get >/dev/null 2>&1; then
        apt-get update -y || true
        apt-get install -y openvpn easy-rsa openssl iptables || true
    elif command -v dnf >/dev/null 2>&1; then
        dnf install -y epel-release || true
        dnf install -y openvpn easy-rsa openssl iptables || true
    elif command -v yum >/dev/null 2>&1; then
        yum install -y epel-release || true
        yum install -y openvpn easy-rsa openssl iptables || true
    elif command -v pacman >/dev/null 2>&1; then
        pacman -Sy --noconfirm openvpn easy-rsa openssl iptables || true
    fi
fi

# 2. Ensure system folders & TUN device
mkdir -p /etc/openvpn/server /etc/openvpn/easy-rsa/pki/reqs /etc/openvpn/easy-rsa/pki/issued /etc/openvpn/easy-rsa/pki/private /etc/openvpn/easy-rsa/pki/inline /run/openvpn /run/openvpn-server /var/log/openvpn
[ -f /etc/openvpn/easy-rsa/vars ] || touch /etc/openvpn/easy-rsa/vars
if [ ! -c /dev/net/tun ]; then
    mkdir -p /dev/net
    mknod /dev/net/tun c 10 200 2>/dev/null || true
    chmod 666 /dev/net/tun 2>/dev/null || true
fi

# 3. Setup easy-rsa folder if available
if [ ! -f "/etc/openvpn/easy-rsa/easyrsa" ]; then
    if [ -d "/usr/share/easy-rsa" ]; then
        cp -rf /usr/share/easy-rsa/* /etc/openvpn/easy-rsa/ 2>/dev/null || true
    elif [ -d "/usr/local/share/easy-rsa" ]; then
        cp -rf /usr/local/share/easy-rsa/* /etc/openvpn/easy-rsa/ 2>/dev/null || true
    fi
fi

# 4. Generate CA + Server Cert using OpenSSL (instant, bulletproof, zero prompts)
if [ ! -f "/etc/openvpn/server/ca.crt" ] || [ ! -f "/etc/openvpn/server/server.crt" ] || [ ! -f "/etc/openvpn/server/server.key" ]; then
    openssl req -new -x509 -days 3650 -nodes -newkey rsa:2048 \
        -keyout /etc/openvpn/server/ca.key -out /etc/openvpn/server/ca.crt \
        -subj "/CN=OpenVPN-CA" >/dev/null 2>&1
    openssl req -new -nodes -newkey rsa:2048 \
        -keyout /etc/openvpn/server/server.key -out /tmp/ovpn_server.csr \
        -subj "/CN=server" >/dev/null 2>&1
    cat << 'EOF_EXT' > /tmp/ovpn_server.ext
basicConstraints = CA:FALSE
keyUsage = digitalSignature, keyEncipherment
extendedKeyUsage = serverAuth
subjectAltName = DNS:server
EOF_EXT
    openssl x509 -req -in /tmp/ovpn_server.csr -CA /etc/openvpn/server/ca.crt -CAkey /etc/openvpn/server/ca.key \
        -CAcreateserial -out /etc/openvpn/server/server.crt -days 3650 -extfile /tmp/ovpn_server.ext >/dev/null 2>&1
    rm -f /tmp/ovpn_server.csr /tmp/ovpn_server.ext
fi

# Sync certs into Easy-RSA PKI directory so client generation and verify work
mkdir -p /etc/openvpn/easy-rsa/pki/issued /etc/openvpn/easy-rsa/pki/private
cp -f /etc/openvpn/server/ca.crt /etc/openvpn/easy-rsa/pki/ca.crt 2>/dev/null || true
cp -f /etc/openvpn/server/ca.key /etc/openvpn/easy-rsa/pki/private/ca.key 2>/dev/null || true
cp -f /etc/openvpn/server/server.crt /etc/openvpn/easy-rsa/pki/issued/server.crt 2>/dev/null || true
cp -f /etc/openvpn/server/server.key /etc/openvpn/easy-rsa/pki/private/server.key 2>/dev/null || true

# 4b. Publish an initially empty CRL: server.conf verifies client certs
# against it (crl-verify), and the daemon refuses to start when the
# file is missing. The panel regenerates it after every revocation.
[ -f /etc/openvpn/easy-rsa/pki/index.txt ] || touch /etc/openvpn/easy-rsa/pki/index.txt
[ -f /etc/openvpn/easy-rsa/pki/index.txt.attr ] || printf 'unique_subject = no\n' > /etc/openvpn/easy-rsa/pki/index.txt.attr
[ -f /etc/openvpn/easy-rsa/pki/serial ] || cp -f /etc/openvpn/easy-rsa/pki/ca.srl /etc/openvpn/easy-rsa/pki/serial 2>/dev/null || printf '01\n' > /etc/openvpn/easy-rsa/pki/serial
[ -f /etc/openvpn/easy-rsa/pki/crlnumber ] || printf '01\n' > /etc/openvpn/easy-rsa/pki/crlnumber
mkdir -p /etc/openvpn/easy-rsa/pki/certs_by_serial
if [ -f /etc/openvpn/easy-rsa/easyrsa ]; then
    (cd /etc/openvpn/easy-rsa && ./easyrsa --batch gen-crl >/dev/null 2>&1 || true)
fi
[ -f /etc/openvpn/easy-rsa/pki/crl.pem ] && cp -f /etc/openvpn/easy-rsa/pki/crl.pem /etc/openvpn/server/crl.pem || true

# 5. Write server.conf
cat << 'EOF_CONF' > /etc/openvpn/server/server.conf
port %d
proto %s
dev tun
topology subnet

ca /etc/openvpn/server/ca.crt
cert /etc/openvpn/server/server.crt
key /etc/openvpn/server/server.key
dh none

server 10.8.0.0 255.255.255.0
ifconfig-pool-persist /etc/openvpn/server/ipp.txt

push "redirect-gateway def1 bypass-dhcp"
%spush "dhcp-option DNS 1.1.1.1"
push "dhcp-option DNS 8.8.8.8"

keepalive 10 60
data-ciphers AES-256-GCM:AES-128-GCM:AES-256-CBC:AES-128-CBC
cipher AES-256-GCM
auth SHA256

tun-mtu 1400
mssfix 1240
sndbuf 524288
rcvbuf 524288
push "sndbuf 524288"
push "rcvbuf 524288"
push "mssfix 1240"
tcp-nodelay

persist-key
persist-tun
status /var/log/openvpn/openvpn-status.log 10
status-version 2
log-append /var/log/openvpn/openvpn.log
verb 1
management 127.0.0.1 7505
duplicate-cn
client-config-dir /etc/openvpn/ccd
crl-verify /etc/openvpn/server/crl.pem
script-security 2
auth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file
client-connect /usr/local/x-ui/bin/openvpn-auth.py
client-disconnect /usr/local/x-ui/bin/openvpn-auth.py
EOF_CONF

cp -f /etc/openvpn/server/server.conf /etc/openvpn/server.conf 2>/dev/null || true

# 5b. Bound the daemon logs: every daemon config log-appends into
# /var/log/openvpn/ with no rotation — a tight error loop once grew
# one log to 5.2 GB and filled the disk (F1). Rotate by size so a
# runaway daemon can never do that again; the panel also enforces a
# size cap from its sync queue (see openvpn_logs.go).
cat << 'EOF_LOGROTATE' > /etc/logrotate.d/x-ui-openvpn
/var/log/openvpn/openvpn.log /var/log/openvpn/openvpn-*.log {
    size 50M
    rotate 3
    compress
    delaycompress
    copytruncate
    missingok
    notifempty
}
EOF_LOGROTATE

# 6. Enable routing & systemd service
sysctl -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || true
sed -i '/net.ipv4.ip_forward/d' /etc/sysctl.conf 2>/dev/null || true
echo "net.ipv4.ip_forward=1" >> /etc/sysctl.conf 2>/dev/null || true

systemctl daemon-reload >/dev/null 2>&1 || true
systemctl stop openvpn@server >/dev/null 2>&1 || true
systemctl disable openvpn@server >/dev/null 2>&1 || true
systemctl enable openvpn-server@server >/dev/null 2>&1 || true
systemctl restart openvpn-server@server >/dev/null 2>&1 || true
`, port, proto, bypassRoutes)

	_, err := s.execPrivilegedBash(ctx, script)
	if err != nil {
		diagCmd := "journalctl -u openvpn-server@server -u openvpn@server -n 12 --no-pager 2>&1 || cat /var/log/openvpn/openvpn.log 2>&1 | tail -n 12"
		diagOut, _ := s.execPrivilegedBash(ctx, diagCmd)
		return fmt.Errorf("auto-install failed: %v (diag: %s)", err, strings.TrimSpace(string(diagOut)))
	}

	s.EnsureNAT()
	return nil
}

// GetLog returns recent journal or log file records for the OpenVPN service.
func (s *OpenVPNService) GetLog() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := "cat /var/log/openvpn/openvpn.log 2>/dev/null | tail -n 100"
	out, err := s.execPrivilegedBash(ctx, cmd)
	if err == nil && len(strings.TrimSpace(string(out))) > 0 {
		return string(out), nil
	}

	cmd = "journalctl -u openvpn-server@server -u openvpn@server -n 100 --no-pager 2>/dev/null"
	out, err = s.execPrivilegedBash(ctx, cmd)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
