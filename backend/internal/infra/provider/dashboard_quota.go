package provider

import (
	"context"
	"errors"

	"github.com/chenyme/grok2api/backend/internal/domain/account"
)

var ErrDashboardQuotaUnavailable = errors.New("未确认可用的个人 Dashboard 周额度")

// DashboardQuotaAdapter reads the personal dashboard with a Web or Console SSO
// credential. A Build OAuth credential must not be sent to this interface.
type DashboardQuotaAdapter interface {
	ReadDashboardQuota(context.Context, account.Credential) (account.DashboardQuota, error)
}
