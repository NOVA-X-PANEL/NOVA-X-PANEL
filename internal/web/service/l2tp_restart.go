package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/logger"
)

// Class D item 3: verified daemon restart. The old restartDaemons logged
// and continued even when systemctl silently did nothing (dead dbus on
// Turkey), leaving xl2tpd/charon running stale in-memory config for days.
// Now: snapshot pid+start-time, try systemctl, verify a fresh process,
// fall back to a direct kill+start, and return a real error if neither
// produced a fresh process (the durable sync queue will retry).
//
// Item 7: the UDP/1701 guard lives here too — the same install/sync path
// (ensureIPSecFirewall, called wherever ensureModuleNAT was called for
// the IPsec stack) applies it idempotently with check-before-add and a
// best-effort persistence save, mirroring ensureModuleNAT's pattern.

type daemonProcState struct {
	PID       int
	StartTime uint64
	Found     bool
}

// daemonRestartVerified is the pure decision function: a restart happened
// iff a process exists now and it is not the exact same process instance
// (pid AND start-time) as before. If nothing ran before, any running
// process counts as started.
func daemonRestartVerified(before, after daemonProcState) bool {
	if !after.Found || after.PID <= 0 {
		return false
	}
	if !before.Found {
		return true
	}
	return after.PID != before.PID || after.StartTime != before.StartTime
}

// parseProcStatStartTime extracts field 22 (starttime) from /proc/<pid>/stat
// content, correctly skipping the parenthesised comm field. Pure.
func parseProcStatStartTime(stat string) (uint64, error) {
	idx := strings.LastIndex(stat, ")")
	if idx < 0 {
		return 0, fmt.Errorf("malformed stat")
	}
	fields := strings.Fields(stat[idx+1:])
	// fields[0] is field 3 (state); starttime is field 22 -> index 19.
	if len(fields) <= 19 {
		return 0, fmt.Errorf("short stat")
	}
	return strconv.ParseUint(fields[19], 10, 64)
}

func procStateForPIDs(pids []int) daemonProcState {
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		st, err := parseProcStatStartTime(string(data))
		if err != nil {
			return daemonProcState{PID: pid, Found: true}
		}
		return daemonProcState{PID: pid, StartTime: st, Found: true}
	}
	return daemonProcState{}
}

func lookupDaemonState(names ...string) daemonProcState {
	for _, name := range names {
		out, err := exec.Command("pidof", name).Output()
		if err != nil {
			continue
		}
		var pids []int
		for _, f := range strings.Fields(string(out)) {
			if n, err := strconv.Atoi(f); err == nil {
				pids = append(pids, n)
			}
		}
		if st := procStateForPIDs(pids); st.Found {
			return st
		}
	}
	return daemonProcState{}
}

type daemonRestartDeps struct {
	snapshot         func(spec daemonSpec) daemonProcState
	systemctlRestart func(unit string) error
	directRestart    func(spec daemonSpec) error
}

type daemonSpec struct {
	label string
	units []string
	procs []string
}

var ipsecDaemonSpecs = []daemonSpec{
	{label: "strongSwan", units: []string{"strongswan-starter", "strongswan", "ipsec"}, procs: []string{"charon", "starter"}},
	{label: "xl2tpd", units: []string{"xl2tpd"}, procs: []string{"xl2tpd"}},
}

// restartDaemonsWith is the testable core: deps are injected so tests can
// stub systemctl to a no-op and assert the direct fallback is exercised,
// or stub both and assert the error surfaces.
func restartDaemonsWith(deps daemonRestartDeps) error {
	return restartDaemonSpecsWith(deps, ipsecDaemonSpecs)
}

// restartDaemonSpecsWith restarts one or more daemon specs with the same
// verified-restart machinery: snapshot pid+start-time, try systemctl,
// verify a fresh process, fall back to a direct kill+start, and return
// a real error if neither produced a fresh process (the durable sync
// queue will retry).
func restartDaemonSpecsWith(deps daemonRestartDeps, specs []daemonSpec) error {
	var errs []string
	for _, spec := range specs {
		before := deps.snapshot(spec)
		for _, unit := range spec.units {
			if err := deps.systemctlRestart(unit); err == nil {
				break
			}
		}
		if daemonRestartVerified(before, deps.snapshot(spec)) {
			continue
		}
		// Service-manager path did not produce a fresh process: fall back
		// to a direct kill + start with the rendered config.
		_ = deps.directRestart(spec)
		if daemonRestartVerified(before, deps.snapshot(spec)) {
			continue
		}
		errs = append(errs, spec.label)
	}
	if len(errs) > 0 {
		return fmt.Errorf("l2tp: daemon restart could not be verified for: %s", strings.Join(errs, ", "))
	}
	return nil
}

// l2tpDaemonRestartDeps builds the production deps for the verified
// restart machinery (shared by the full-stack restart and the
// charon-only restart below).
func l2tpDaemonRestartDeps() daemonRestartDeps {
	return daemonRestartDeps{
		snapshot: func(spec daemonSpec) daemonProcState { return lookupDaemonState(spec.procs...) },
		systemctlRestart: func(unit string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, err := execModulePrivileged(ctx, "systemctl", "restart", unit)
			return err
		},
		directRestart: func(spec daemonSpec) error {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if spec.label == "xl2tpd" {
				_, _ = execModulePrivileged(ctx, "pkill", "-x", "xl2tpd")
				time.Sleep(300 * time.Millisecond)
				_, err := execModulePrivileged(ctx, "xl2tpd", "-c", l2tpXl2tpdConfPath)
				return err
			}
			_, _ = execModulePrivileged(ctx, "ipsec", "stop")
			_, _ = execModulePrivileged(ctx, "pkill", "-x", "charon")
			time.Sleep(300 * time.Millisecond)
			_, err := execModulePrivileged(ctx, "ipsec", "start")
			return err
		},
	}
}

func (s *L2TPService) restartDaemons() error {
	return restartDaemonsWith(l2tpDaemonRestartDeps())
}

// restartStrongSwanVerified restarts ONLY the strongSwan stack (charon)
// with the verified machinery above. xl2tpd is untouched: an
// ipsec.conf change must not bounce PPP sessions. Used when a re-render
// changed conn/CHILD content (see restartCharonForConnChange): a plain
// `ipsec reload` re-reads the file but does not reliably apply CHILD
// traffic-selector changes to the running daemon.
func (s *L2TPService) restartStrongSwanVerified() error {
	return restartDaemonSpecsWith(l2tpDaemonRestartDeps(), []daemonSpec{ipsecDaemonSpecs[0]})
}

// missingIPSecConns returns the wanted conn names absent from `ipsec
// statusall` output (the "Connections:" section lists one
// "<name>: ..." header line per loaded conn). Pure — unit tested.
func missingIPSecConns(status string, want map[string]bool) []string {
	loaded := map[string]bool{}
	inConns := false
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "Connections:") {
			inConns = true
			continue
		}
		if !inConns {
			continue
		}
		if strings.HasPrefix(line, "Security Associations") {
			break
		}
		trimmed := strings.TrimSpace(line)
		if idx := strings.Index(trimmed, ":"); idx > 0 {
			loaded[trimmed[:idx]] = true
		}
	}
	var missing []string
	for name := range want {
		if !loaded[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

// restartCharonForConnChange restarts charon after an ipsec.conf
// re-render changed conn/CHILD content, then verifies the fresh charon
// has the wanted conns loaded. A failure surfaces as a sync failure so
// the durable queue retries (the retry's `ipsec reload` still loads
// the conns even when no restart is due). Skipped when strongSwan is
// not installed (same guard as SyncSecrets) or when no conn is wanted
// at all (a disable-only render needs no restart: the stale-SA sweep
// already tore those sessions down).
func (s *L2TPService) restartCharonForConnChange(wantConns map[string]bool) error {
	if len(wantConns) == 0 {
		return nil
	}
	if _, err := exec.LookPath("ipsec"); err != nil {
		logger.Warningf("l2tp: ipsec.conf changed but strongSwan is not installed, skipping charon restart: %v", err)
		return nil
	}
	if err := s.restartStrongSwanVerified(); err != nil {
		return fmt.Errorf("restart charon after ipsec.conf change: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := execModulePrivileged(ctx, "ipsec", "statusall")
	if err != nil {
		return fmt.Errorf("charon restarted but ipsec statusall failed: %v", err)
	}
	if missing := missingIPSecConns(string(out), wantConns); len(missing) > 0 {
		return fmt.Errorf("charon restarted but conns not loaded: %s", strings.Join(missing, ", "))
	}
	logger.Warningf("l2tp: charon restarted for ipsec.conf change; wanted conns loaded")
	return nil
}

// l2tp1701GuardScript is the idempotent (check-before-add) firewall script
// for item 7: accept UDP/1701 only under an IPsec policy, drop cleartext
// UDP/1701, then best-effort persist (netfilter-persistent may be absent,
// in which case the panel re-applies the guard on every install/sync —
// the self-healing route Turkey must rely on).
func l2tp1701GuardScript() string {
	return `
iptables -C INPUT -p udp --dport 1701 -m policy --dir in --pol ipsec -j ACCEPT 2>/dev/null || iptables -A INPUT -p udp --dport 1701 -m policy --dir in --pol ipsec -j ACCEPT
iptables -C INPUT -p udp --dport 1701 -j DROP 2>/dev/null || iptables -A INPUT -p udp --dport 1701 -j DROP
netfilter-persistent save >/dev/null 2>&1 || iptables-save > /etc/iptables/rules.v4 2>/dev/null || true
`
}

func ensureL2TP1701Guard() {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, _ = execModuleBash(ctx, l2tp1701GuardScript())
}

// ensureIPSecFirewall applies NAT/FORWARD for the effective L2TP subnet
// plus every distinct IKEv2 pool (item 2), and the 1701 guard (item 7).
// It replaces the bare ensureModuleNAT(moduleSubnet) calls on the IPsec
// install/sync path.
func ensureIPSecFirewall(l2tpSubnet string, ikev2Pools []string) {
	seen := map[string]bool{}
	for _, sn := range append([]string{l2tpSubnet}, ikev2Pools...) {
		sn = strings.TrimSpace(sn)
		if sn == "" || seen[sn] {
			continue
		}
		seen[sn] = true
		ensureModuleNAT(sn)
	}
	ensureL2TP1701Guard()
}
