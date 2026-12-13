package service

import (
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestApplyAdminQuotaStatsUsesQuotaUsageNotModuleTotal(t *testing.T) {
	// Historical module traffic is far over the limit, but the admin quota
	// was reset, so stored quota usage is small: not limited, low percent.
	agg := &OpenVPNAdminUsage{TotalUsed: 5000}
	applyAdminQuotaStats(agg, &model.User{DataLimit: 1000, UsedBytes: 100})
	if agg.IsLimited {
		t.Fatal("admin with quota usage below limit marked limited")
	}
	if agg.UsagePercent != 10 {
		t.Fatalf("UsagePercent = %v, want 10", agg.UsagePercent)
	}
	if agg.TotalUsed != 5000 {
		t.Fatalf("TotalUsed changed to %d", agg.TotalUsed)
	}

	agg = &OpenVPNAdminUsage{TotalUsed: 10}
	applyAdminQuotaStats(agg, &model.User{DataLimit: 1000, UsedBytes: 1500})
	if !agg.IsLimited || agg.UsagePercent != 100 {
		t.Fatalf("over-limit admin: limited=%v percent=%v", agg.IsLimited, agg.UsagePercent)
	}

	agg = &OpenVPNAdminUsage{TotalUsed: 10}
	applyAdminQuotaStats(agg, &model.User{DataLimit: 0, UsedBytes: 1500})
	if agg.IsLimited || agg.UsagePercent != 0 {
		t.Fatalf("unlimited admin: limited=%v percent=%v", agg.IsLimited, agg.UsagePercent)
	}
}
