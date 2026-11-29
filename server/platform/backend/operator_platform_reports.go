package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	commercehttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/commerce"
)

type operatorReportSource = commerce.ReportSource
type operatorReportIssue = commerce.ReportIssue
type operatorReportRetry = commerce.ReportRetry

func (a *API) registerPlatformReportRoutes() error {
	return commercehttp.RegisterOperatorReports(a.operator, a.store.reports, func(provider string) bool {
		return a.platforms[provider].Report.Provider != nil
	}, func(ctx context.Context, actor Identity) error {
		return a.authorizeOperator(ctx, actor, "purchases.read")
	})
}
