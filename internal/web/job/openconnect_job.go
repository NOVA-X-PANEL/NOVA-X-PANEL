package job

import (
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// OpenConnectJob periodically syncs ocserv session traffic (occtl deltas +
// disconnect-script finals) into the database and enforces per-user quota,
// expiry, disabled and combined-block state via ocpasswd locks and
// `occtl terminate`.
type OpenConnectJob struct {
	openconnectService service.OpenConnectService
}

func NewOpenConnectJob() *OpenConnectJob {
	return &OpenConnectJob{}
}

func (j *OpenConnectJob) Run() {
	j.openconnectService.SyncTrafficAndEnforceLimits()
}
