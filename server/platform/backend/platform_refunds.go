package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
)

type platformReconciliation = commerce.Reconciliation
type platformPurchaseReversal = commerce.PurchaseReversal

const (
	reconcilePlatformPurchasePermission = commerce.ReconcilePermission
	reversalRecovered                   = commerce.ReversalRecovered
	reversalInsufficient                = commerce.ReversalInsufficient
	reversalOwnerUnavailable            = commerce.ReversalOwnerUnavailable
)

var errPlatformOrderReversed = commerce.ErrOrderReversed

// ApplyPlatformOrderReport accepts evidence from an installed commerce adapter.
func (s *Store) ApplyPlatformOrderReport(ctx context.Context, provider string, evidence VerifiedPlatformOrder) (commerce.Reconciliation, error) {
	return s.purchases.ApplyOrderReport(ctx, provider, evidence)
}
