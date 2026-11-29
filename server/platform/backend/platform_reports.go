package backend

import (
	"context"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
)

type PlatformReportProvider = commerce.ReportProvider
type PlatformReportConfig = commerce.ReportConfig
type PlatformSettlementPage = commerce.SettlementPage
type PlatformSettlementEntry = commerce.SettlementEntry

func reportSource(config PlatformConfig) commerce.ReportSourceConfig {
	return commerce.ReportSourceConfig{Key: config.Key, Report: config.Report, Subscriptions: config.Subscriptions}
}

func (a *API) runPlatformMaintenance(ctx context.Context, config PlatformConfig) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		a.maintainPlatform(ctx, config)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *API) maintainPlatform(ctx context.Context, config PlatformConfig) {
	run := func(label string, fn func(context.Context) error) {
		work, cancel := context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		if err := fn(work); err != nil && ctx.Err() == nil {
			a.logger.WarnContext(ctx, "Platform maintenance delayed", "provider", config.Key, "job", label)
		}
	}
	if config.Report.Provider != nil {
		run("pull_report", func(work context.Context) error { return a.store.reports.Pull(work, reportSource(config)) })
		run("reconcile_report", func(work context.Context) error { return a.store.reports.Deliver(work, reportSource(config)) })
	}
	if config.RefundRequester != nil {
		run("refund", func(work context.Context) error { return a.ProcessPlatformRefundRequests(work, config.Key) })
	}
	if config.AgreementProvider != nil {
		run("agreements", func(work context.Context) error { return a.RefreshDuePlatformSubscriptionAgreements(work, config.Key) })
	}
}
