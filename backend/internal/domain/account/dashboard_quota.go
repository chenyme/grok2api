package account

import "time"

// DashboardQuota is a confirmed personal weekly pool for display only. It is
// independent of the provider-specific counters and limits used for routing.
type DashboardQuota struct {
	PlanName    string
	UsedCents   int
	BudgetCents int
	ResetAt     time.Time
	SyncedAt    time.Time
}

func (q DashboardQuota) Available(now time.Time) bool {
	return q.PlanName != "" && q.BudgetCents >= 0 && q.UsedCents >= 0 && !q.SyncedAt.IsZero() && q.ResetAt.After(now)
}
