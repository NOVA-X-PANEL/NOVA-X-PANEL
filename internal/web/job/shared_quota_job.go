package job

import (
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// SharedQuotaJob enforces the combined (cross-module) traffic limit and
// expiry for subscription identities that own users in several VPN modules
// (Xray + OpenVPN + OpenConnect + L2TP). See service.SharedQuotaService for
// the exact semantics.
type SharedQuotaJob struct {
	sharedQuotaService service.SharedQuotaService
}

func NewSharedQuotaJob() *SharedQuotaJob {
	return &SharedQuotaJob{}
}

func (j *SharedQuotaJob) Run() {
	j.sharedQuotaService.EnforceCombinedQuotas()
}
