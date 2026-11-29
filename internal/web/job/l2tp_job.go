package job

import (
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// L2TPJob periodically folds PPP interface counters (ip-up/ip-down hook
// records) into the database, re-renders the secrets files so disabled /
// expired / over-quota / combined-blocked users can no longer log in, and
// kills live sessions of ineligible users.
type L2TPJob struct {
	l2tpService service.L2TPService
}

func NewL2TPJob() *L2TPJob {
	return &L2TPJob{}
}

func (j *L2TPJob) Run() {
	j.l2tpService.SyncTrafficAndEnforceLimits()
}
