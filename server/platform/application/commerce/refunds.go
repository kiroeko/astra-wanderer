package commerce

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	orders "github.com/kiroeko/astra-wanderer/server/platform/services/economy/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const (
	RefundPermission           = "purchases.refund"
	RefundPending              = orders.RefundPending
	RefundConfirmed            = orders.RefundConfirmed
	RefundDeclined             = orders.RefundDeclined
	RefundEvidenceMismatch     = orders.RefundEvidenceMismatch
	platformRefundQueryTimeout = 4 * time.Second
)

var (
	ErrMerchantDeclined               = errors.New("merchant declined refund")
	errPlatformRefundEvidenceMismatch = errors.New("merchant refund evidence mismatched")
)

type RefundRequest = orders.RefundRequest

func verifiedRefundOrder(ctx context.Context, config SettlementProvider, purchase orders.Fulfillment) (VerifiedOrder, error) {
	query, cancel := context.WithTimeout(ctx, platformRefundQueryTimeout)
	defer cancel()
	evidence, err := config.OrderVerifier.VerifyOrder(query, purchase.Order)
	if err != nil {
		return VerifiedOrder{}, err
	}
	if !evidence.Valid() {
		return VerifiedOrder{}, ErrUnavailable
	}
	if !purchase.Matches(evidence.Purchase) {
		return VerifiedOrder{}, errPlatformRefundEvidenceMismatch
	}
	return evidence, nil
}

func finishUnverifiedPlatformRefund(ctx context.Context, claim orders.RefundClaim, evidenceErr error) error {
	status := RefundPending
	if errors.Is(evidenceErr, errPlatformRefundEvidenceMismatch) {
		status = RefundEvidenceMismatch
	}
	return claim.Finish(ctx, status)
}

// ProcessRefund advances one durable command per call. The merchant checks run
// outside a transaction while the claimed order is leased.
func (s *Purchases) ProcessRefund(ctx context.Context, config SettlementProvider) error {
	provider := config.Key
	if config.OrderVerifier == nil || config.RefundRequester == nil {
		return nil
	}
	claim, err := orders.ClaimRefund(ctx, s.db, provider)
	if postgres.IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	purchase, err := orders.ReadFulfillment(ctx, s.db, provider, claim.Order())
	if err != nil {
		return err
	}
	evidence, err := verifiedRefundOrder(ctx, config, purchase)
	if err != nil {
		return finishUnverifiedPlatformRefund(ctx, claim, err)
	}
	if evidence.State != OrderPaid {
		_, err = s.ApplyOrderReport(ctx, provider, evidence)
		return err
	}
	if claim.Submitted() {
		return claim.Finish(ctx, RefundPending)
	}
	// A timeout or process loss can follow merchant acceptance before the
	// settlement read reflects it. Follow-up attempts then only read.
	ready, err := claim.MarkSubmitted(ctx)
	if err != nil || !ready {
		return err
	}
	send, cancel := context.WithTimeout(ctx, platformRefundQueryTimeout)
	err = config.RefundRequester.RequestRefund(send, claim.Order())
	cancel()
	if !errors.Is(err, ErrMerchantDeclined) {
		return claim.Finish(ctx, RefundPending)
	}
	evidence, err = verifiedRefundOrder(ctx, config, purchase)
	if err != nil {
		return finishUnverifiedPlatformRefund(ctx, claim, err)
	}
	if evidence.State == OrderPaid {
		return claim.Finish(ctx, RefundDeclined)
	}
	_, err = s.ApplyOrderReport(ctx, provider, evidence)
	return err
}

func (s *Purchases) RequestRefund(ctx context.Context, actor identity.Identity, access [32]byte,
	config SettlementProvider, order, request, reason string) (RefundRequest, error) {
	provider := config.Key
	var locked orders.LockedOrder
	return staff.RecordChangeWithFingerprint(ctx, s.db, actor, RefundPermission,
		request, "request_platform_refund", provider+"/"+order, reason, nil, nil, nil,
		func(*sql.Tx) (RefundRequest, error) {
			if config.RefundRequester == nil || config.OrderVerifier == nil {
				return RefundRequest{}, ErrUnavailable
			}
			return locked.QueueRefund(ctx)
		}, func(tx *sql.Tx) error {
			var err error
			locked, err = orders.LockOrderTx(ctx, tx, provider, order)
			if err != nil {
				return err
			}
			if err := lockAccount(ctx, tx, actor.ID); err != nil {
				return err
			}
			if err := staff.RequireTx(ctx, tx, actor, "purchases.read", RefundPermission); err != nil {
				return err
			}
			return identity.LockAccessSession(ctx, tx, actor, access)
		})
}
