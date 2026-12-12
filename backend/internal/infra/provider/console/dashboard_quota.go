package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/chenyme/grok2api/backend/internal/domain/account"
	egressdomain "github.com/chenyme/grok2api/backend/internal/domain/egress"
	infraegress "github.com/chenyme/grok2api/backend/internal/infra/egress"
	"github.com/chenyme/grok2api/backend/internal/infra/provider"
)

const workosPlanInfoPath = "/dashboard/api/dashboard/get-plan-info"

func (a *Adapter) ReadDashboardQuota(ctx context.Context, credential account.Credential) (account.DashboardQuota, error) {
	if credential.AuthType != account.AuthTypeSSO || (credential.Provider != account.ProviderWeb && credential.Provider != account.ProviderConsole) {
		return account.DashboardQuota{}, provider.ErrDashboardQuotaUnavailable
	}
	sso, err := a.cipher.Decrypt(credential.EncryptedAccessToken)
	if err != nil || strings.TrimSpace(sso) == "" {
		return account.DashboardQuota{}, provider.ErrDashboardQuotaUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, consoleQuotaTimeout)
	defer cancel()
	scope := egressdomain.ScopeWeb
	if credential.Provider == account.ProviderConsole {
		scope = egressdomain.ScopeConsole
	}
	lease, err := a.egress.AcquireCredential(ctx, scope, credential)
	if err != nil {
		return account.DashboardQuota{}, err
	}
	defer lease.Release()
	if remaining := a.breaker.blocked(lease.NodeID); remaining > 0 {
		return account.DashboardQuota{}, &egressBlockedError{retryAfter: remaining}
	}

	session, cached := a.decodeWorkOSSession(credential)
	if cached {
		quota, err := a.readDashboardQuotaWithSession(ctx, sso, session, lease)
		if !errors.Is(err, provider.ErrUnauthorized) {
			return quota, a.dashboardQuotaError(lease, err)
		}
	}
	session, err = a.loginWorkOS(ctx, sso, lease)
	if err != nil {
		return account.DashboardQuota{}, a.dashboardQuotaError(lease, err)
	}
	quota, err := a.readDashboardQuotaWithSession(ctx, sso, session, lease)
	if err == nil && credential.Provider == account.ProviderConsole {
		a.saveWorkOSSession(ctx, credential.ID, session)
	}
	return quota, a.dashboardQuotaError(lease, err)
}

func (a *Adapter) dashboardQuotaError(lease *infraegress.Lease, err error) error {
	if errors.Is(err, errCloudflareRejected) {
		delay, _ := a.breaker.trip(lease.NodeID)
		return &egressBlockedError{retryAfter: delay}
	}
	if err == nil {
		a.breaker.reset(lease.NodeID)
	}
	return err
}

func (a *Adapter) readDashboardQuotaWithSession(ctx context.Context, sso string, session workosSession, lease *infraegress.Lease) (account.DashboardQuota, error) {
	planData, err := a.readDashboardQuotaJSON(ctx, http.MethodPost, workosPlanInfoPath, strings.NewReader("{}"), sso, session, lease)
	if err != nil {
		return account.DashboardQuota{}, err
	}
	planName, err := parseDashboardPlanName(planData)
	if err != nil {
		return account.DashboardQuota{}, err
	}
	usageData, err := a.readDashboardQuotaJSON(ctx, http.MethodGet, workosUsagePath, nil, sso, session, lease)
	if err != nil {
		return account.DashboardQuota{}, err
	}
	return parseDashboardQuota(usageData, planName, time.Now().UTC())
}

func (a *Adapter) readDashboardQuotaJSON(ctx context.Context, method, path string, payload io.Reader, sso string, session workosSession, lease *infraegress.Lease) ([]byte, error) {
	status, data, err := a.requestDashboardJSON(ctx, method, path, payload, sso, session, lease)
	if err != nil {
		return nil, err
	}
	switch {
	case status >= 200 && status < 300:
		return data, nil
	case status == http.StatusUnauthorized:
		return nil, provider.ErrUnauthorized
	case status == http.StatusForbidden && cloudflareRejection(data) != "":
		return nil, errCloudflareRejected
	default:
		return nil, fmt.Errorf("Dashboard %s 接口返回 %d", method, status)
	}
}

func parseDashboardPlanName(data []byte) (string, error) {
	var payload struct {
		IsMerged bool `json:"isMerged"`
		PlanInfo struct {
			Name   string `json:"planName"`
			Period string `json:"includedUsagePeriod"`
		} `json:"planInfo"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return "", provider.ErrDashboardQuotaUnavailable
	}
	name := strings.TrimSpace(payload.PlanInfo.Name)
	if !payload.IsMerged || payload.PlanInfo.Period != "INCLUDED_USAGE_PERIOD_WEEKLY" || name == "" || len(name) > 96 {
		return "", provider.ErrDashboardQuotaUnavailable
	}
	return name, nil
}

func parseDashboardQuota(data []byte, planName string, now time.Time) (account.DashboardQuota, error) {
	var payload struct {
		Availability string                     `json:"availability"`
		Weekly       map[string]json.RawMessage `json:"weeklyIncludedUsage"`
	}
	if json.Unmarshal(data, &payload) != nil || (payload.Availability != "" && payload.Availability != "available") {
		return account.DashboardQuota{}, provider.ErrDashboardQuotaUnavailable
	}
	budget, budgetOK, budgetOverflow := jsonCents(payload.Weekly["budgetCents"])
	used, usedOK, usedOverflow := jsonCents(payload.Weekly["usedCents"])
	reset, resetOK := jsonTimestamp(payload.Weekly["resetsAt"])
	if !budgetOK || budgetOverflow || budget < 0 || !usedOK || usedOverflow || used < 0 || !resetOK || !reset.After(now) {
		return account.DashboardQuota{}, provider.ErrDashboardQuotaUnavailable
	}
	return account.DashboardQuota{PlanName: planName, BudgetCents: budget, UsedCents: used, ResetAt: reset, SyncedAt: now}, nil
}

var _ provider.DashboardQuotaAdapter = (*Adapter)(nil)
