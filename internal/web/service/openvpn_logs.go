package service

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/logger"
)

// OpenVPN daemon-log bounding (F1).
//
// Every per-inbound daemon config renders `log-append
// /var/log/openvpn/openvpn-<name>.log` with no rotation, so a tight
// error loop (a dead TUN fd, 2026-12-07) grew one log to 5.2 GB and
// filled Turkey's disk 100%. Two backstops, both owned by the panel:
//
//   - a logrotate config (/etc/logrotate.d/x-ui-openvpn) installed
//     whenever a daemon config is rendered, so the distro's daily
//     logrotate run rotates oversize logs; and
//   - a panel-side cap enforced from the VPN sync queue's periodic
//     drain (hourly at most): any daemon log over openVPNLogMaxBytes
//     is truncated to its last openVPNLogKeepBytes, copytruncate-style
//     (the daemon holds the file O_APPEND, so truncation is safe —
//     later writes land at the new end of file).
//
// The render also dropped verb 3 → verb 1 (see
// RenderOpenVPNServerConfig): accounting comes from management polling,
// not the log, and verb 1 still records errors and connect/disconnect
// notices while cutting routine volume.

// openVPNLogRotatePath is a var so tests can redirect it.
var openVPNLogRotatePath = "/etc/logrotate.d/x-ui-openvpn"

// openVPNLogDir is the directory every daemon log lives in.
const openVPNLogDir = "/var/log/openvpn"

// openVPNLogMaxBytes is the panel-side cap trigger; openVPNLogKeepBytes
// is how much tail a capped log keeps.
const (
	openVPNLogMaxBytes  = 100 << 20 // 100 MiB
	openVPNLogKeepBytes = 1 << 20   // 1 MiB
)

// openVPNLogRotateConfig is the logrotate stanza for the daemon logs:
// size-based rotation (a runaway daemon is capped between the daily
// runs), copytruncate so the running daemon keeps its fd.
func openVPNLogRotateConfig() string {
	return `/var/log/openvpn/openvpn.log /var/log/openvpn/openvpn-*.log {
    size 50M
    rotate 3
    compress
    delaycompress
    copytruncate
    missingok
    notifempty
}
`
}

// ensureOpenVPNLogrotate installs the logrotate config when it is
// missing or stale. Best-effort by design: on a host without
// logrotate (or without permission to write /etc/logrotate.d) the
// panel-side cap still bounds the logs, so a failure here must never
// fail the caller.
func ensureOpenVPNLogrotate() {
	want := openVPNLogRotateConfig()
	if cur, err := os.ReadFile(openVPNLogRotatePath); err == nil && string(cur) == want {
		return
	}
	if err := os.MkdirAll(filepath.Dir(openVPNLogRotatePath), 0o755); err != nil {
		logger.Warningf("openvpn logs: cannot create logrotate dir: %v", err)
		return
	}
	if err := os.WriteFile(openVPNLogRotatePath, []byte(want), 0o644); err != nil {
		// LOUD on purpose: a silent failure here once let a runaway
		// daemon log fill the disk (5.2 GB, 2026-12-07). The usual
		// cause is the panel's systemd sandbox: x-ui.service runs
		// ProtectSystem=full and /etc/logrotate.d is not in its
		// ReadWritePaths — add it via a drop-in (e.g.
		// /etc/systemd/system/x-ui.service.d/40-x-ui-logrotate.conf
		// with ReadWritePaths=-/etc/logrotate.d), then
		// daemon-reload + restart x-ui. The panel-side hourly cap
		// still bounds the logs meanwhile, so this never fails the
		// caller — but it must be visible in the journal.
		logger.Warningf("openvpn logs: cannot install logrotate config: %v (x-ui.service ProtectSystem=full blocks /etc/logrotate.d — add ReadWritePaths=-/etc/logrotate.d via a drop-in, then daemon-reload + restart x-ui)", err)
		return
	}
	logger.Infof("openvpn logs: installed logrotate config at %s", openVPNLogRotatePath)
}

// isOpenVPNStatusLog reports whether a daemon-log path is a status
// file (rewritten in place by the daemon every 10 s, never appended):
// those are bounded by construction and need no cap.
func isOpenVPNStatusLog(path string) bool {
	return strings.HasPrefix(filepath.Base(path), "openvpn-status")
}

// capOpenVPNLogFile truncates one daemon log to its last keepBytes
// when it exceeds maxBytes. Returns true when it truncated.
func capOpenVPNLogFile(path string, maxBytes, keepBytes int64) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.Size() <= maxBytes || keepBytes <= 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	tail := make([]byte, keepBytes)
	if _, err := f.ReadAt(tail, fi.Size()-keepBytes); err != nil {
		return false
	}
	// Drop a torn first line so the kept tail starts clean.
	if i := strings.IndexByte(string(tail), '\n'); i >= 0 {
		tail = tail[i+1:]
	}
	if err := os.WriteFile(path, tail, 0o644); err != nil {
		return false
	}
	return true
}

// capOpenVPNLogs truncates every oversize daemon log in the log dir
// and returns how many files it capped.
func capOpenVPNLogs() int {
	paths, err := filepath.Glob(filepath.Join(openVPNLogDir, "openvpn*.log"))
	if err != nil {
		return 0
	}
	capped := 0
	for _, p := range paths {
		if isOpenVPNStatusLog(p) {
			continue
		}
		if capOpenVPNLogFile(p, openVPNLogMaxBytes, openVPNLogKeepBytes) {
			logger.Warningf("openvpn logs: capped oversize daemon log %s", p)
			capped++
		}
	}
	return capped
}

var openVPNLogCapLastUnix atomic.Int64

// maybeCapOpenVPNLogs runs capOpenVPNLogs at most once an hour; it is
// the hook the VPN sync queue's periodic drain calls.
func maybeCapOpenVPNLogs() {
	now := time.Now().Unix()
	last := openVPNLogCapLastUnix.Load()
	if now-last < 3600 {
		return
	}
	if !openVPNLogCapLastUnix.CompareAndSwap(last, now) {
		return
	}
	capOpenVPNLogs()
}
