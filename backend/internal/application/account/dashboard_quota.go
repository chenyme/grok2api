package account

import (
	"context"
	"errors"
	"strconv"
	"time"

	accountdomain "github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/infra/provider"
	"github.com/chenyme/grok2api/backend/internal/infra/security"
)

type dashboardQuotaRepository interface {
	GetDashboardQuotas(context.Context, []uint64) (map[uint64]accountdomain.DashboardQuota, error)
	SaveDashboardQuota(context.Context, uint64, string, accountdomain.DashboardQuota) error
	ClearDashboardQuota(context.Context, uint64, string) error
}

// Web is the hub of the existing high-confidence provider links. A standalone
// Console SSO can use its own snapshot. Unlinked Build OAuth has no SSO source.
func dashboardQuotaSourceID(credential accountdomain.Credential) uint64 {
	if credential.Provider == accountdomain.ProviderWeb {
		return credential.ID
	}
	if credential.Provider == accountdomain.ProviderConsole || credential.Provider == accountdomain.ProviderBuild {
		for _, linked := range credential.LinkedAccounts {
			if linked.Provider == accountdomain.ProviderWeb && linked.ID != 0 {
				return linked.ID
			}
		}
		if credential.Provider == accountdomain.ProviderConsole {
			return credential.ID
		}
	}
	return 0
}

func (s *Service) loadDashboardQuotas(ctx context.Context, credentials []accountdomain.Credential) (map[uint64]accountdomain.DashboardQuota, error) {
	store, ok := s.accounts.(dashboardQuotaRepository)
	if !ok {
		return nil, nil
	}
	ids := make([]uint64, 0, len(credentials))
	seen := make(map[uint64]struct{}, len(credentials))
	for _, credential := range credentials {
		id := dashboardQuotaSourceID(credential)
		if _, exists := seen[id]; id == 0 || exists {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return store.GetDashboardQuotas(ctx, ids)
}

func currentDashboardQuota(credential accountdomain.Credential, quotas map[uint64]accountdomain.DashboardQuota, now time.Time) *accountdomain.DashboardQuota {
	value, ok := quotas[dashboardQuotaSourceID(credential)]
	if !ok || !value.Available(now) {
		return nil
	}
	return &value
}

// RefreshDashboardQuota updates only the new management snapshot. It must not
// disable an inference account or clear its existing billing/quota state.
func (s *Service) RefreshDashboardQuota(ctx context.Context, id uint64) error {
	store, ok := s.accounts.(dashboardQuotaRepository)
	if !ok || s.providers == nil {
		return provider.ErrDashboardQuotaUnavailable
	}
	credential, err := s.accounts.Get(ctx, id)
	if err != nil {
		return mapRepositoryError(err)
	}
	sourceID := dashboardQuotaSourceID(credential)
	if sourceID == 0 {
		return provider.ErrDashboardQuotaUnavailable
	}
	adapter, _ := s.providers.Get(accountdomain.ProviderConsole)
	reader, ok := adapter.(provider.DashboardQuotaAdapter)
	if !ok {
		return provider.ErrDashboardQuotaUnavailable
	}
	_, err, _ = s.quotaSyncs.Do("dashboard:"+strconv.FormatUint(sourceID, 10), func() (any, error) {
		source, err := s.accounts.Get(ctx, sourceID)
		if err != nil {
			return nil, mapRepositoryError(err)
		}
		if source.AuthType != accountdomain.AuthTypeSSO || source.AuthStatus != accountdomain.AuthStatusActive || source.EncryptedAccessToken == "" {
			return nil, provider.ErrDashboardQuotaUnavailable
		}
		fingerprint := security.HashToken(source.EncryptedAccessToken)
		quota, err := reader.ReadDashboardQuota(ctx, source)
		if err == nil && !quota.Available(s.now()) {
			err = provider.ErrDashboardQuotaUnavailable
		}
		if err != nil {
			// Cancellation is not evidence that the upstream data is unavailable.
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.Join(err, store.ClearDashboardQuota(ctx, sourceID, fingerprint))
		}
		return nil, store.SaveDashboardQuota(ctx, sourceID, fingerprint, quota)
	})
	return err
}

func (s *Service) RefreshDashboardQuotas(ctx context.Context, value accountdomain.Provider, ids []uint64, all bool, progress BatchProgressObserver) (int, int, error) {
	var err error
	if all {
		ids, err = s.accounts.ListEnabledAccountIDs(ctx, value, false)
	} else {
		ids, err = normalizeBatchIDs(ids)
	}
	if err != nil {
		return 0, 0, err
	}
	return s.runAccountBatch(ctx, "dashboard_quota_sync", ids, s.syncPool, progress, s.RefreshDashboardQuota)
}
