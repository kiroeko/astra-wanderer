package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
)

type platformRefundRequest = commerce.RefundRequest

const (
	refundPlatformPurchasePermission = commerce.RefundPermission
	platformRefundPending            = commerce.RefundPending
	platformRefundConfirmed          = commerce.RefundConfirmed
	platformRefundDeclined           = commerce.RefundDeclined
	platformRefundEvidenceMismatch   = commerce.RefundEvidenceMismatch
)

var errPlatformRefundDeclined = commerce.ErrMerchantDeclined

func settlementProvider(provider string, config PlatformConfig) commerce.SettlementProvider {
	return commerce.SettlementProvider{Key: provider, OrderVerifier: config.OrderVerifier, RefundRequester: config.RefundRequester}
}

func (a *API) ProcessPlatformRefundRequests(ctx context.Context, provider string) error {
	return a.store.purchases.ProcessRefund(ctx, settlementProvider(provider, a.platforms[provider]))
}
