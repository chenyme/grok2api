package relational

import (
	"context"
	"time"

	"github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/infra/security"
	"gorm.io/gorm/clause"
)

type dashboardQuotaModel struct {
	AccountID             uint64        `gorm:"primaryKey;autoIncrement:false"`
	Account               *accountModel `gorm:"foreignKey:AccountID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	CredentialFingerprint string        `gorm:"size:64;not null"`
	PlanName              string        `gorm:"size:96;not null"`
	UsedCents             int           `gorm:"not null"`
	BudgetCents           int           `gorm:"not null"`
	ResetAt               time.Time     `gorm:"not null"`
	SyncedAt              time.Time     `gorm:"not null"`
}

func (dashboardQuotaModel) TableName() string { return "account_dashboard_quotas" }

func (r *AccountRepository) GetDashboardQuotas(ctx context.Context, sourceIDs []uint64) (map[uint64]account.DashboardQuota, error) {
	result := make(map[uint64]account.DashboardQuota, len(sourceIDs))
	if len(sourceIDs) == 0 {
		return result, nil
	}
	var rows []struct {
		Snapshot         dashboardQuotaModel `gorm:"embedded"`
		EncryptedPrimary string
	}
	if err := r.db.db.WithContext(ctx).Table("account_dashboard_quotas AS q").
		Select("q.*, c.encrypted_primary").
		Joins("JOIN account_credentials AS c ON c.account_id = q.account_id").
		Joins("JOIN provider_accounts AS a ON a.id = q.account_id").
		Where("q.account_id IN ? AND c.auth_type = ? AND a.auth_status = ?", sourceIDs, account.AuthTypeSSO, account.AuthStatusActive).
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, item := range rows {
		row := item.Snapshot
		if security.HashToken(item.EncryptedPrimary) != row.CredentialFingerprint {
			continue
		}
		result[row.AccountID] = account.DashboardQuota{PlanName: row.PlanName, UsedCents: row.UsedCents, BudgetCents: row.BudgetCents, ResetAt: row.ResetAt, SyncedAt: row.SyncedAt}
	}
	return result, nil
}

func (r *AccountRepository) SaveDashboardQuota(ctx context.Context, sourceID uint64, fingerprint string, quota account.DashboardQuota) error {
	row := dashboardQuotaModel{
		AccountID: sourceID, CredentialFingerprint: fingerprint, PlanName: quota.PlanName, UsedCents: quota.UsedCents,
		BudgetCents: quota.BudgetCents, ResetAt: quota.ResetAt, SyncedAt: quota.SyncedAt,
	}
	return r.db.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "account_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"credential_fingerprint", "plan_name", "used_cents", "budget_cents", "reset_at", "synced_at"}),
	}).Create(&row).Error
}

func (r *AccountRepository) ClearDashboardQuota(ctx context.Context, sourceID uint64, fingerprint string) error {
	return r.db.db.WithContext(ctx).Delete(&dashboardQuotaModel{}, "account_id = ? AND credential_fingerprint = ?", sourceID, fingerprint).Error
}
