package service

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// fixed7: the durable VPN daemon-sync queue behind the inbound write
// endpoints. These tests pin the queue mechanics — supersede,
// durability across a drain failure, completion — with a stubbed
// executor; the real executor's per-kind dispatch is exercised by the
// missing-inbound test at the bottom, which must complete without
// touching any daemon.

func countSyncTasks(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := database.GetDB().Model(&model.VpnSyncTask{}).Count(&n).Error; err != nil {
		t.Fatalf("count sync tasks: %v", err)
	}
	return n
}

func stubSyncExecutor(t *testing.T, fn func(*model.VpnSyncTask) error) {
	t.Helper()
	orig := executeVpnSyncTask
	executeVpnSyncTask = fn
	t.Cleanup(func() { executeVpnSyncTask = orig })
}

func TestVpnSyncQueueSupersedeAndDrain(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	ib := &model.VpnInbound{Id: 42, Kind: model.VpnInboundKindOpenVPN, Name: "eu-west", Port: 1196, Proto: "udp"}
	if err := EnqueueVpnInboundSync(ib); err != nil {
		t.Fatalf("enqueue sync: %v", err)
	}
	if err := EnqueueVpnInboundSync(ib); err != nil {
		t.Fatalf("enqueue sync again: %v", err)
	}
	if n := countSyncTasks(t); n != 1 {
		t.Fatalf("a second sync for the same inbound must supersede the first; tasks = %d", n)
	}
	if err := EnqueueVpnInboundRemove(ib, false); err != nil {
		t.Fatalf("enqueue remove: %v", err)
	}
	if n := countSyncTasks(t); n != 1 {
		t.Fatalf("a remove must supersede the queued sync; tasks = %d", n)
	}

	var drained []model.VpnSyncTask
	stubSyncExecutor(t, func(task *model.VpnSyncTask) error {
		drained = append(drained, *task)
		return nil
	})
	DrainVpnSyncQueue()
	if len(drained) != 1 || drained[0].Action != model.VpnSyncActionRemove || drained[0].InboundId != 42 {
		t.Fatalf("drained = %+v, want the single remove task for inbound 42", drained)
	}
	if n := countSyncTasks(t); n != 0 {
		t.Fatalf("a successful drain must delete the task; tasks = %d", n)
	}
}

func TestVpnSyncQueueFailureKeepsTask(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	ib := &model.VpnInbound{Id: 7, Kind: model.VpnInboundKindOpenVPN, Name: "slow-host", Port: 1197, Proto: "udp"}
	if err := EnqueueVpnInboundSync(ib); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	stubSyncExecutor(t, func(*model.VpnSyncTask) error {
		return errors.New("context deadline exceeded")
	})
	DrainVpnSyncQueue()

	var tasks []model.VpnSyncTask
	if err := database.GetDB().Find(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("a failed sync must stay queued for retry; tasks = %d", len(tasks))
	}
	if tasks[0].Attempts != 1 || tasks[0].LastError != "context deadline exceeded" {
		t.Fatalf("kept task = %+v, want attempts=1 with the failure recorded", tasks[0])
	}

	// Once the host recovers, the next drain converges and clears it.
	stubSyncExecutor(t, func(*model.VpnSyncTask) error { return nil })
	DrainVpnSyncQueue()
	if n := countSyncTasks(t); n != 0 {
		t.Fatalf("the retried task must clear on success; tasks = %d", n)
	}
}

// TestVpnSyncQueueSyncForMissingInboundCompletes runs the REAL
// executor: a sync queued for an inbound that no longer exists is
// complete (nothing to materialise), not a failure — and must not
// reach any daemon code.
func TestVpnSyncQueueSyncForMissingInboundCompletes(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))

	ib := &model.VpnInbound{Id: 999999, Kind: model.VpnInboundKindOpenVPN, Name: "ghost", Port: 1198, Proto: "udp"}
	if err := EnqueueVpnInboundSync(ib); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	DrainVpnSyncQueue()
	if n := countSyncTasks(t); n != 0 {
		t.Fatalf("sync for a missing inbound must drain as complete; tasks = %d", n)
	}
}
