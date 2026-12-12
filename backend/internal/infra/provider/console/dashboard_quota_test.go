package console

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/infra/provider"
)

func TestReadDashboardQuotaUsesConfirmedPlanAndWeeklyPool(t *testing.T) {
	for _, merged := range []bool{true, false} {
		t.Run(fmt.Sprintf("merged=%t", merged), func(t *testing.T) {
			reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
			stub := &dashboardStub{t: t, usageBody: fmt.Sprintf(`{"availability":"available","weeklyIncludedUsage":{"usedCents":18,"budgetCents":100,"resetsAt":%q}}`, reset.Format(time.RFC3339))}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != workosPlanInfoPath {
					stub.ServeHTTP(w, r)
					return
				}
				if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("x-cursor-dashboard-surface") != "v2" {
					t.Error("unexpected get-plan-info request")
				}
				if cookie, err := r.Cookie(workosCookieSessionToken); err != nil || cookie.Value != "session-1" {
					t.Error("plan request did not reuse the Dashboard session")
				}
				if body, err := io.ReadAll(r.Body); err != nil || string(body) != "{}" {
					t.Error("unexpected get-plan-info request payload")
				}
				fmt.Fprintf(w, `{"planInfo":{"planName":"Free","billingCycleEnd":"2000000000000","includedUsagePeriod":"INCLUDED_USAGE_PERIOD_WEEKLY"},"isMerged":%t}`, merged)
			}))
			defer server.Close()
			adapter, credential := newConsoleTestAdapter(t, server.URL)
			adapter.UpdateConfig(Config{BaseURL: server.URL, SessionBaseURL: server.URL, TimeoutSeconds: 5})
			credential.Provider = account.ProviderWeb // A linked Build account uses its Web SSO source.
			quota, err := adapter.ReadDashboardQuota(t.Context(), credential)
			if !merged {
				if !errors.Is(err, provider.ErrDashboardQuotaUnavailable) || stub.usageCalls.Load() != 0 {
					t.Fatalf("unmerged result: %v; usage calls: %d", err, stub.usageCalls.Load())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if quota.PlanName != "Free" || quota.UsedCents != 18 || quota.BudgetCents != 100 || !quota.ResetAt.Equal(reset) || !quota.Available(time.Now()) {
				t.Fatalf("quota = %+v", quota)
			}
			if stub.logins.Load() != 1 || stub.usageCalls.Load() != 1 {
				t.Fatalf("dashboard calls: login=%d, usage=%d", stub.logins.Load(), stub.usageCalls.Load())
			}
		})
	}
}

func TestParseDashboardQuotaDistinguishesMissingUsageFromZero(t *testing.T) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	if _, err := parseDashboardQuota([]byte(`{"weeklyIncludedUsage":{"budgetCents":100,"resetsAt":"2026-12-16T00:00:00Z"}}`), "Free", now); err == nil {
		t.Fatal("missing usage was treated as zero")
	}
	quota, err := parseDashboardQuota([]byte(`{"weeklyIncludedUsage":{"budgetCents":100,"usedCents":0,"resetsAt":"2026-12-16T00:00:00Z"}}`), "Free", now)
	if err != nil || quota.UsedCents != 0 {
		t.Fatalf("explicit zero: quota=%+v err=%v", quota, err)
	}
}
