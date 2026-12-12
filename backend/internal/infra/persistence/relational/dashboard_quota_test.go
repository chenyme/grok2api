package relational

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/infra/security"
)

func TestDashboardSnapshotDoesNotSurviveCredentialReplacement(t *testing.T) {
	ctx := t.Context()
	db, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "dashboard-quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	repo := NewAccountRepository(db)
	web := createLinkedAccountTestCredential(t, ctx, repo, account.Credential{
		Provider: account.ProviderWeb, AuthType: account.AuthTypeSSO, Name: "display only", SourceKey: "test-sso",
	})
	now := time.Now().UTC().Truncate(time.Second)
	quota := account.DashboardQuota{PlanName: "Free", BudgetCents: 100, UsedCents: 18, ResetAt: now.Add(time.Hour), SyncedAt: now}
	if err := repo.SaveDashboardQuota(ctx, web.ID, security.HashToken(web.EncryptedAccessToken), quota); err != nil {
		t.Fatal(err)
	}
	values, err := repo.GetDashboardQuotas(ctx, []uint64{web.ID})
	if err != nil || values[web.ID] != quota {
		t.Fatalf("stored quota=%+v err=%v", values, err)
	}
	if err := db.db.WithContext(ctx).Model(&accountCredentialModel{}).Where("account_id = ?", web.ID).Update("encrypted_primary", "new-test-sso").Error; err != nil {
		t.Fatal(err)
	}
	values, err = repo.GetDashboardQuotas(ctx, []uint64{web.ID})
	if err != nil || len(values) != 0 {
		t.Fatalf("old snapshot is still available after credential replacement: %+v err=%v", values, err)
	}
}
