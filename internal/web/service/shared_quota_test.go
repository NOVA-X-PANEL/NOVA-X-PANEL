package service

import "testing"

const gb = 1024 * 1024 * 1024

func TestSummarizeIdentityCombinedUsage(t *testing.T) {
	rows := []ModuleUsageRow{
		{Up: 100, Down: 200, TotalGB: 10, ExpiryTime: 5000},
		{Up: 300, Down: 400, TotalGB: 10, ExpiryTime: 5000},
		{Up: 0, Down: 0, TotalGB: 0, ExpiryTime: 0},
	}
	sum := SummarizeIdentity(rows, 1000, 10*gb, 5000, 1000)
	if sum.Used != 2000 {
		t.Fatalf("used must sum xray + all modules, got %d", sum.Used)
	}
	if sum.Limit != 10*gb {
		t.Fatalf("limit must be the plan value, not a sum of module limits, got %d", sum.Limit)
	}
	if sum.Expiry != 5000 {
		t.Fatalf("expiry must be the earliest positive, got %d", sum.Expiry)
	}
	if sum.Breached {
		t.Fatal("under limit and before expiry must not breach")
	}
}

func TestSummarizeIdentityBreaches(t *testing.T) {
	rows := []ModuleUsageRow{{Up: 6 * gb, Down: 5 * gb, TotalGB: 10}}
	if sum := SummarizeIdentity(rows, 0, 0, 0, 1000); !sum.Breached {
		t.Fatal("combined usage over the limit must breach even split across modules")
	}
	// Each module alone is under its own limit; together with Xray they breach.
	rows = []ModuleUsageRow{{Up: 4 * gb, Down: 0, TotalGB: 10}}
	if sum := SummarizeIdentity(rows, 7*gb, 10*gb, 0, 1000); !sum.Breached {
		t.Fatal("xray + module usage over the limit must breach")
	}
	// Expiry breach.
	rows = []ModuleUsageRow{{TotalGB: 0, ExpiryTime: 500}}
	if sum := SummarizeIdentity(rows, 0, 0, 0, 1000); !sum.Breached {
		t.Fatal("past the earliest expiry must breach")
	}
}

func TestSummarizeIdentityUnlimitedAndZero(t *testing.T) {
	sum := SummarizeIdentity(nil, 0, 0, 0, 1000)
	if sum.Used != 0 || sum.Limit != 0 || sum.Expiry != 0 || sum.Breached {
		t.Fatalf("empty identity must be a clean zero summary, got %+v", sum)
	}
	// An unlimited (0) module row must not erase a real Xray limit.
	rows := []ModuleUsageRow{{Up: 1, Down: 1, TotalGB: 0}}
	sum = SummarizeIdentity(rows, 0, 5*gb, 0, 1000)
	if sum.Limit != 5*gb {
		t.Fatalf("unlimited module row erased the xray limit: %d", sum.Limit)
	}
}
