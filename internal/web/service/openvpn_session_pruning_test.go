package service

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// H3 regression: ApplyLiveSessionDeltas treated ANY session list as
// the complete live set and deleted every stored session row missing
// from it. The scoped status view passes only one inbound's sessions,
// and the aggregate poll silently dropped daemons that failed to
// answer — both wiped the other inbounds' rows, and the next poll
// re-credited those sessions' FULL counters (double counting). The
// fix: partial snapshots credit deltas but never prune; pruning is
// reserved for full-coverage snapshots.

func seedOvpnAccountingUser(t *testing.T, name string) {
	t.Helper()
	if err := database.GetDB().Create(&model.OpenVPNUser{Name: name, Enable: true}).Error; err != nil {
		t.Fatalf("create user %s: %v", name, err)
	}
}

func ovpnUserTotals(t *testing.T, name string) (up, down int64) {
	t.Helper()
	var u model.OpenVPNUser
	if err := database.GetDB().Where("name = ?", name).First(&u).Error; err != nil {
		t.Fatalf("load user %s: %v", name, err)
	}
	return u.Up, u.Down
}

func ovpnSessionRows(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := database.GetDB().Model(&model.OpenVPNSession{}).Count(&n).Error; err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	return n
}

func TestOpenVPNPartialSnapshotNeverPrunesOrDoubleCounts(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := &OpenVPNService{}
	seedOvpnAccountingUser(t, "alice")
	seedOvpnAccountingUser(t, "bob")

	alice := OpenVPNLiveSession{CommonName: "alice", RealAddress: "1.2.3.4:5000", VirtualAddress: "10.8.0.10", BytesReceived: 1000, BytesSent: 2000, ConnectedSince: "2026-12-03 10:00:00"}
	bob := OpenVPNLiveSession{CommonName: "bob", RealAddress: "5.6.7.8:6000", VirtualAddress: "10.8.0.11", BytesReceived: 500, BytesSent: 600, ConnectedSince: "2026-12-03 10:00:00"}

	// Complete poll: both inbounds report. Rows are created and the
	// full counters credited (first sighting).
	if err := svc.ApplyLiveSessionDeltas([]OpenVPNLiveSession{alice, bob}); err != nil {
		t.Fatalf("full apply: %v", err)
	}
	if up, down := ovpnUserTotals(t, "alice"); up != 1000 || down != 2000 {
		t.Fatalf("alice totals = %d/%d, want 1000/2000", up, down)
	}
	if n := ovpnSessionRows(t); n != 2 {
		t.Fatalf("session rows = %d, want 2", n)
	}

	// Partial snapshot: only bob's inbound is covered (scoped status
	// view, or alice's daemon failed to answer the aggregate poll).
	// Bob's growth is credited by delta; alice's row and totals must
	// be left completely untouched.
	bobGrown := bob
	bobGrown.BytesReceived, bobGrown.BytesSent = 700, 900
	if err := svc.ApplyLiveSessionDeltasPartial([]OpenVPNLiveSession{bobGrown}); err != nil {
		t.Fatalf("partial apply: %v", err)
	}
	if up, down := ovpnUserTotals(t, "bob"); up != 700 || down != 900 {
		t.Fatalf("bob totals = %d/%d, want 700/900 (delta crediting)", up, down)
	}
	if up, down := ovpnUserTotals(t, "alice"); up != 1000 || down != 2000 {
		t.Fatalf("alice totals = %d/%d after partial apply, want unchanged 1000/2000", up, down)
	}
	if n := ovpnSessionRows(t); n != 2 {
		t.Fatalf("session rows = %d after partial apply, want 2 (no pruning)", n)
	}

	// A second partial pass credits bob's delta only — alice is not
	// re-credited in full (the double-count the bug produced).
	bobGrown.BytesReceived, bobGrown.BytesSent = 750, 950
	if err := svc.ApplyLiveSessionDeltasPartial([]OpenVPNLiveSession{bobGrown}); err != nil {
		t.Fatalf("partial apply 2: %v", err)
	}
	if up, down := ovpnUserTotals(t, "bob"); up != 750 || down != 950 {
		t.Fatalf("bob totals = %d/%d, want 750/950", up, down)
	}
	if up, down := ovpnUserTotals(t, "alice"); up != 1000 || down != 2000 {
		t.Fatalf("alice totals = %d/%d after partial apply 2, want unchanged 1000/2000", up, down)
	}

	// The next COMPLETE poll (both daemons answering, alice gone)
	// prunes alice's ended session — and still never re-credits her.
	bobGrown.BytesReceived, bobGrown.BytesSent = 800, 1000
	if err := svc.ApplyLiveSessionDeltas([]OpenVPNLiveSession{bobGrown}); err != nil {
		t.Fatalf("full apply 2: %v", err)
	}
	if n := ovpnSessionRows(t); n != 1 {
		t.Fatalf("session rows = %d after complete apply, want 1 (alice pruned)", n)
	}
	if up, down := ovpnUserTotals(t, "alice"); up != 1000 || down != 2000 {
		t.Fatalf("alice totals = %d/%d after prune, want unchanged 1000/2000", up, down)
	}
	if up, down := ovpnUserTotals(t, "bob"); up != 800 || down != 1000 {
		t.Fatalf("bob totals = %d/%d, want 800/1000", up, down)
	}
}

func TestPollInboundSessionsCoverage(t *testing.T) {
	sess := OpenVPNLiveSession{CommonName: "alice", RealAddress: "1.2.3.4:5000"}
	query := func(addr string) ([]OpenVPNLiveSession, error) {
		if addr == "down" {
			return nil, errors.New("connection refused")
		}
		return []OpenVPNLiveSession{sess}, nil
	}

	sessions, failed := pollInboundSessions([]string{"up", "down"}, query)
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1 (only the reporting inbound)", len(sessions))
	}
	if len(failed) != 1 || failed[0] != "down" {
		t.Fatalf("failed = %v, want [down] — a partial snapshot must be detectable", failed)
	}

	sessions, failed = pollInboundSessions([]string{"up"}, query)
	if len(sessions) != 1 || len(failed) != 0 {
		t.Fatalf("all-reporting poll: sessions=%d failed=%v, want 1 session and no failures", len(sessions), failed)
	}
}
