package account

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	accountdomain "github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/infra/persistence/relational"
	"github.com/chenyme/grok2api/backend/internal/infra/provider"
	"github.com/chenyme/grok2api/backend/internal/infra/runtime/memory"
)

func TestDashboardQuotaShowsOneSnapshotForLinkedProviders(t *testing.T) {
	now := time.Now().UTC()
	quota := accountdomain.DashboardQuota{PlanName: "Free", BudgetCents: 100, UsedCents: 18, ResetAt: now.Add(time.Hour), SyncedAt: now}
	values := map[uint64]accountdomain.DashboardQuota{7: quota}
	webLink := []accountdomain.LinkedAccount{{ID: 7, Provider: accountdomain.ProviderWeb}}
	for _, credential := range []accountdomain.Credential{
		{ID: 7, Provider: accountdomain.ProviderWeb},
		{ID: 8, Provider: accountdomain.ProviderConsole, LinkedAccounts: webLink},
		{ID: 9, Provider: accountdomain.ProviderBuild, LinkedAccounts: webLink},
	} {
		if got := currentDashboardQuota(credential, values, now); got == nil || *got != quota {
			t.Fatalf("provider %s returned %v, want the shared snapshot", credential.Provider, got)
		}
		if got := currentDashboardQuota(credential, values, quota.ResetAt); got != nil {
			t.Fatalf("provider %s showed a previous week's quota", credential.Provider)
		}
	}
	if got := currentDashboardQuota(accountdomain.Credential{ID: 9, Provider: accountdomain.ProviderBuild}, values, now); got != nil {
		t.Fatal("unlinked Build account unexpectedly used another account's Dashboard quota")
	}
}

func TestDashboardQuotaRefreshDoesNotChangeRoutingState(t *testing.T) {
	ctx := t.Context()
	db, err := relational.OpenSQLite(ctx, filepath.Join(t.TempDir(), "dashboard-quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	repo := relational.NewAccountRepository(db)
	makeAccount := func(value accountdomain.Provider, auth accountdomain.AuthType) accountdomain.Credential {
		t.Helper()
		credential, _, err := repo.UpsertByIdentity(ctx, accountdomain.Credential{
			Provider: value, AuthType: auth, Name: string(value), SourceKey: string(value), UserID: "linked-test-user",
			EncryptedAccessToken: "synthetic-credential-" + string(value), AuthStatus: accountdomain.AuthStatusActive, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return credential
	}
	web := makeAccount(accountdomain.ProviderWeb, accountdomain.AuthTypeSSO)
	build := makeAccount(accountdomain.ProviderBuild, accountdomain.AuthTypeOAuth)
	console := makeAccount(accountdomain.ProviderConsole, accountdomain.AuthTypeSSO)
	for _, id := range []uint64{web.ID, build.ID, console.ID} {
		if err := repo.ReconcileProviderLinks(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := repo.ReplaceQuotaWindows(ctx, web.ID, accountdomain.WebTierBasic, now, []accountdomain.QuotaWindow{{
		Mode: "fast", Remaining: 7, Total: 10, SyncedAt: &now, UpdatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	adapter := &dashboardQuotaReaderStub{quota: accountdomain.DashboardQuota{PlanName: "Free", UsedCents: 18, BudgetCents: 100, ResetAt: now.Add(time.Hour), SyncedAt: now}}
	service := NewService(repo, nil, nil, nil, provider.NewRegistry(adapter), nil, memory.NewLockStore())
	if err := service.RefreshDashboardQuota(ctx, build.ID); err != nil || adapter.source != web.ID {
		t.Fatalf("refresh via Build: source=%d err=%v", adapter.source, err)
	}
	linked, err := repo.Get(ctx, console.ID)
	if err != nil {
		t.Fatal(err)
	}
	values, err := service.loadDashboardQuotas(ctx, []accountdomain.Credential{linked})
	if value := currentDashboardQuota(linked, values, now); err != nil || value == nil || *value != adapter.quota {
		t.Fatalf("Console dashboard quota=%v err=%v", value, err)
	}
	adapter.err = provider.ErrUnauthorized
	if err := service.RefreshDashboardQuota(ctx, console.ID); !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("refresh failure=%v", err)
	}
	values, err = repo.GetDashboardQuotas(ctx, []uint64{web.ID})
	if err != nil || len(values) != 0 {
		t.Fatalf("unavailable Dashboard snapshot still present: %v err=%v", values, err)
	}
	windows, err := repo.GetQuotaWindows(ctx, []uint64{web.ID})
	if err != nil || len(windows[web.ID]) != 1 || windows[web.ID][0].Remaining != 7 {
		t.Fatalf("legacy routing windows=%v err=%v", windows, err)
	}
	web, err = repo.Get(ctx, web.ID)
	if err != nil || !web.Enabled || web.AuthStatus != accountdomain.AuthStatusActive {
		t.Fatalf("Dashboard failure changed the inference account: enabled=%t auth=%s err=%v", web.Enabled, web.AuthStatus, err)
	}
}

type dashboardQuotaReaderStub struct {
	quota  accountdomain.DashboardQuota
	source uint64
	err    error
}

func (*dashboardQuotaReaderStub) Provider() accountdomain.Provider {
	return accountdomain.ProviderConsole
}

func (s *dashboardQuotaReaderStub) ReadDashboardQuota(_ context.Context, credential accountdomain.Credential) (accountdomain.DashboardQuota, error) {
	s.source = credential.ID
	return s.quota, s.err
}
