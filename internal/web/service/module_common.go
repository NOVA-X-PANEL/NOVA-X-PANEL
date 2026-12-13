package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// This file holds the shared building blocks for the panel's standalone VPN
// daemon modules (OpenVPN, OpenConnect/ocserv, L2TP/IPsec). The OpenVPN
// module predates the others and keeps its own copies of some of these; the
// newer modules share the helpers here so their behaviour (status JSON
// shape, RBAC scoping, privileged exec, NAT) stays identical.

// VPNAccessScope defines the permission boundary for the acting admin.
// Mode: 0 = None, 1 = Own, 2 = All. Mirrors OpenVPNAccessScope.
type VPNAccessScope struct {
	AdminID int
	Mode    int
	IsOwner bool
}

// Per-module aliases so each service keeps its own public type name, exactly
// like OpenVPNService uses OpenVPNAccessScope.
type OpenConnectAccessScope = VPNAccessScope
type L2TPAccessScope = VPNAccessScope

// VPNClientInfo is the client row shape returned by every module's status
// endpoint. It intentionally matches OpenVPNClientInfo's JSON field names so
// the frontend can render all modules' client tables with one component.
type VPNClientInfo struct {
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
}

type OpenConnectClientInfo = VPNClientInfo
type L2TPClientInfo = VPNClientInfo

// VPNConnectedClient is one live session row in a module's status payload.
type VPNConnectedClient struct {
	CommonName     string `json:"common_name"`
	RealAddress    string `json:"real_address"`
	BytesReceived  string `json:"bytes_received"`
	BytesSent      string `json:"bytes_sent"`
	ConnectedSince string `json:"connected_since"`
}

type OpenConnectConnectedClient = VPNConnectedClient
type L2TPConnectedClient = VPNConnectedClient

// systemd-run probing.
//
// The privileged helpers prefer systemd-run (it escapes the panel's
// own systemd sandbox), falling back to a direct exec when it fails.
// The historical implementation ran the systemd-run attempt under the
// CALLER's whole context: on a host whose dbus is degraded, systemd-run
// hangs until that context expires — and because the attempt consumed
// the entire budget, the direct fallback then started with an already
// expired context and failed instantly with "context deadline
// exceeded". Every privileged call on such a host therefore burned
// its full timeout (20–60 s) and still failed.
//
// Now the systemd-run attempt gets its own short probe budget, the
// direct fallback runs under the caller's (still live) context, and a
// failed attempt marks systemd-run unusable for a cooldown so a burst
// of privileged calls pays the probe cost at most once per cooldown
// window. On a healthy host systemd-run answers in milliseconds and
// nothing changes.
const (
	systemdRunProbeTimeout = 8 * time.Second
	systemdRunRetryDelay   = 2 * time.Minute
)

var systemdRunLastFailure atomic.Int64 // unixnano; 0 = usable

func systemdRunUsable() bool {
	last := systemdRunLastFailure.Load()
	return last == 0 || time.Since(time.Unix(0, last)) >= systemdRunRetryDelay
}

func noteSystemdRunResult(ok bool) {
	if ok {
		systemdRunLastFailure.Store(0)
	} else {
		systemdRunLastFailure.Store(time.Now().UnixNano())
	}
}

func runPrivilegedCmd(ctx context.Context, bin string, args []string, stdin string, env map[string]string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if env != nil {
		cmd.Env = os.Environ()
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	return cmd.CombinedOutput()
}

// execPrivilegedWithFallback is the shared engine behind the module
// privileged helpers: try systemd-run under a short probe context,
// then fall back to a direct exec under the caller's context.
func execPrivilegedWithFallback(ctx context.Context, stdin string, env map[string]string, name string, args []string) ([]byte, error) {
	if systemdRun, err := exec.LookPath("systemd-run"); err == nil && systemdRunUsable() {
		sdArgs := []string{"--quiet", "--pipe", "--wait"}
		for k, v := range env {
			sdArgs = append(sdArgs, "--setenv="+k+"="+v)
		}
		sdArgs = append(sdArgs, name)
		sdArgs = append(sdArgs, args...)
		probeCtx, cancel := context.WithTimeout(ctx, systemdRunProbeTimeout)
		out, err := runPrivilegedCmd(probeCtx, systemdRun, sdArgs, stdin, nil)
		cancel()
		if err == nil {
			noteSystemdRunResult(true)
			return out, nil
		}
		noteSystemdRunResult(false)
	}
	return runPrivilegedCmd(ctx, name, args, stdin, env)
}

// execModulePrivileged runs a command through systemd-run when available
// (same escalation path OpenVPNService.execPrivileged uses), falling back to
// a direct exec.
func execModulePrivileged(ctx context.Context, name string, args ...string) ([]byte, error) {
	return execPrivilegedWithFallback(ctx, "", nil, name, args)
}

// execModulePrivilegedStdin is execModulePrivileged with stdin attached
// (ocpasswd reads the new password from stdin when there is no TTY).
func execModulePrivilegedStdin(ctx context.Context, stdin string, name string, args ...string) ([]byte, error) {
	return execPrivilegedWithFallback(ctx, stdin, nil, name, args)
}

// execModulePrivilegedEnv is execModulePrivileged with extra environment
// variables (e.g. OCCTL_SOCKET to address a non-default ocserv instance).
// With systemd-run the variables are passed via --setenv so they survive
// the escalation boundary.
func execModulePrivilegedEnv(ctx context.Context, env map[string]string, name string, args ...string) ([]byte, error) {
	return execPrivilegedWithFallback(ctx, "", env, name, args)
}

// execModuleBash runs a shell script with the same escalation policy as
// OpenVPNService.execPrivilegedBash.
func execModuleBash(ctx context.Context, script string) ([]byte, error) {
	tmpFile, err := os.CreateTemp("", "vpn_module_*.sh")
	if err == nil {
		defer os.Remove(tmpFile.Name())
		if _, err := tmpFile.WriteString(script); err == nil {
			_ = tmpFile.Close()
			_ = os.Chmod(tmpFile.Name(), 0755)
			return execPrivilegedWithFallback(ctx, "", nil, "bash", []string{tmpFile.Name()})
		}
	}
	return execPrivilegedWithFallback(ctx, "", nil, "bash", []string{"-c", script})
}

// writeModuleConfigFile persists a daemon config file (secrets, hooks,
// per-user configs) for the standalone VPN modules.
//
// It first tries the atomic route — write "<path>.tmp", then rename over
// the target — so a crash can never leave a torn file. That route fails
// outright in the panel's systemd sandbox (ProtectSystem=full): the
// ReadWritePaths whitelist names the target FILES (e.g. /etc/ipsec.secrets)
// but not their .tmp siblings in the same read-only directory, so creating
// the sibling is refused even though the target itself is writable. When
// the atomic route fails for that reason, fall back to a direct write of
// the target — the file the sandbox actually whitelists. If both routes
// fail, the caller gets the direct-write error (with the atomic error
// wrapped in for diagnosis): a config sync must never fail silently,
// because the daemons authenticate against these files.
func writeModuleConfigFile(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err == nil {
		if err := os.Rename(tmp, path); err == nil {
			return nil
		} else {
			_ = os.Remove(tmp)
			if derr := os.WriteFile(path, data, perm); derr != nil {
				return fmt.Errorf("atomic rename failed (%v) and direct write failed: %w", err, derr)
			}
			return nil
		}
	} else {
		if derr := os.WriteFile(path, data, perm); derr != nil {
			return fmt.Errorf("temp write failed (%v) and direct write failed: %w", err, derr)
		}
		return nil
	}
}

// moduleSettingGet / moduleSettingSet read and write the panel's key/value
// settings table. They are thin exported-for-the-package wrappers over the
// same storage the OpenVPN module uses (getOpenVPNSetting/setOpenVPNSetting)
// so every module's settings live side by side.
func moduleSettingGet(key, fallback string) string { return getOpenVPNSetting(key, fallback) }
func moduleSettingSet(key, val string) error       { return setOpenVPNSetting(key, val) }

// ensureModuleNAT enables IPv4 forwarding and installs a scoped MASQUERADE +
// FORWARD pair for one module subnet (same shape as OpenVPNService.EnsureNAT,
// minus the OpenVPN-specific config surgery).
func ensureModuleNAT(subnetCIDR string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	script := fmt.Sprintf(`
sysctl -w net.ipv4.ip_forward=1 >/dev/null 2>&1
grep -q "^net.ipv4.ip_forward=1" /etc/sysctl.conf 2>/dev/null || echo "net.ipv4.ip_forward=1" >> /etc/sysctl.conf 2>/dev/null
IFACE=$(ip route show default 2>/dev/null | awk '{print $5}' | head -n1)
[ -z "$IFACE" ] && IFACE="eth0"
iptables -t nat -C POSTROUTING -s %[1]s -o "$IFACE" -j MASQUERADE 2>/dev/null || iptables -t nat -A POSTROUTING -s %[1]s -o "$IFACE" -j MASQUERADE
iptables -C FORWARD -s %[1]s -j ACCEPT 2>/dev/null || iptables -A FORWARD -s %[1]s -j ACCEPT
iptables -C FORWARD -d %[1]s -m state --state RELATED,ESTABLISHED -j ACCEPT 2>/dev/null || iptables -A FORWARD -d %[1]s -m state --state RELATED,ESTABLISHED -j ACCEPT
netfilter-persistent save >/dev/null 2>&1 || true
`, subnetCIDR)
	_, _ = execModuleBash(ctx, script)
}

// applyAdminQuotaStats fills the quota fields of a module admin-usage row
// from the admin's stored quota usage (traffic since the last admin-quota
// reset). The row's TotalUsed stays the module's historical client total;
// only the limit flag and percent describe the admin quota, so resetting
// the quota clears them without touching client counters.
func applyAdminQuotaStats(agg *OpenVPNAdminUsage, adminUser *model.User) {
	agg.DataLimit = adminUser.DataLimit
	agg.DataLimitStr = FormatBytes(adminUser.DataLimit)
	agg.IsLimited = adminUser.DataLimit > 0 && adminUser.UsedBytes >= adminUser.DataLimit
	agg.UsagePercent = 0
	if adminUser.DataLimit > 0 && adminUser.UsedBytes > 0 {
		agg.UsagePercent = float64(adminUser.UsedBytes) / float64(adminUser.DataLimit) * 100
		if agg.UsagePercent > 100 {
			agg.UsagePercent = 100
		}
	}
}

// moduleClientInfo builds the shared status-row for one module user.
// onlineIPs maps a lower-cased user name to its live session addresses.
func moduleClientInfo(
	name, password string,
	enable bool,
	totalGB, expiryTime int64,
	limitIP int,
	up, down int64,
	createdAtMs int64,
	ownerAdminId int,
	ownerUsername string,
	subId, subUrl string,
	onlineIPs map[string][]string,
	nowMs int64,
) VPNClientInfo {
	totalUsed := up + down
	totalBytes := totalGB * 1024 * 1024 * 1024
	percent := float64(0)
	limitStr := "∞"
	if totalBytes > 0 {
		percent = float64(totalUsed) / float64(totalBytes) * 100
		if percent > 100 {
			percent = 100
		}
		limitStr = FormatBytes(totalBytes)
	}
	ips := onlineIPs[strings.ToLower(name)]
	if ips == nil {
		ips = []string{}
	}
	created := ""
	if createdAtMs > 0 {
		created = time.UnixMilli(createdAtMs).Format("2006-01-02 15:04:05")
	}
	return VPNClientInfo{
		Name:               name,
		Password:           password,
		Enable:             enable,
		TotalGB:            totalGB,
		ExpiryTime:         expiryTime,
		LimitIP:            limitIP,
		Up:                 up,
		Down:               down,
		TotalUsed:          totalUsed,
		TrafficUsedStr:     FormatBytes(totalUsed),
		TrafficLimitStr:    limitStr,
		TrafficPercent:     percent,
		CreatedAt:          created,
		IsConnected:        len(ips) > 0,
		ConnectedIPs:       ips,
		CurrentConnections: len(ips),
		IsExpired:          expiryTime > 0 && nowMs >= expiryTime,
		IsTrafficExceeded:  totalBytes > 0 && totalUsed >= totalBytes,
		OwnerAdminId:       ownerAdminId,
		OwnerAdminUsername: ownerUsername,
		SubId:              subId,
		SubUrl:             subUrl,
	}
}

// canManageModuleClient enforces an access scope against one module user row
// (owner of the row), mirroring OpenVPNService.CanManageClient. ownerAdminId
// is the row's owner; pass -1 when the row does not exist.
func canManageModuleClient(scope VPNAccessScope, displayName string, ownerAdminId int, moduleLabel string) error {
	if scope.IsOwner || scope.Mode == 2 {
		return nil
	}
	if scope.Mode == 0 {
		return fmt.Errorf("شما اجازه دسترسی به کلاینت‌های %s را ندارید", moduleLabel)
	}
	if ownerAdminId < 0 {
		return fmt.Errorf("کلاینت '%s' یافت نشد", displayName)
	}
	if ownerAdminId != scope.AdminID {
		return fmt.Errorf("شما فقط مجاز به مدیریت کلاینت‌های اختصاصی خود هستید")
	}
	return nil
}

// adminUsernamesById loads id -> username for owner display in status lists.
func adminUsernamesById() map[int]string {
	out := map[int]string{}
	db := database.GetDB()
	if db == nil {
		return out
	}
	var admins []model.User
	_ = db.Find(&admins).Error
	for _, a := range admins {
		out[a.Id] = a.Username
	}
	return out
}

// adminDataLimitReached reports whether the owning admin's panel data quota
// is exhausted (same gate OpenVPNService.AddClient applies).
func adminDataLimitReached(ownerAdminId int) bool {
	if ownerAdminId <= 0 {
		return false
	}
	db := database.GetDB()
	if db == nil {
		return false
	}
	var adminUser model.User
	if err := db.Where("id = ?", ownerAdminId).First(&adminUser).Error; err != nil {
		return false
	}
	return adminUser.DataLimit > 0 && adminUser.UsedBytes >= adminUser.DataLimit
}
