package commerce

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const (
	RefundPermission           = "purchases.refund"
	RefundPending              = "pending"
	RefundConfirmed            = "confirmed"
	RefundDeclined             = "declined"
	RefundEvidenceMismatch     = "evidence_mismatch"
	platformRefundQueryTimeout = 4 * time.Second
)

var (
	ErrMerchantDeclined               = errors.New("merchant declined refund")
	errPlatformRefundEvidenceMismatch = errors.New("merchant refund evidence mismatched")
)

type RefundRequest struct {
	Status      string    `json:"status"`
	RequestedAt time.Time `json:"requested_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func queuePlatformRefundRequest(ctx context.Context, tx *sql.Tx, provider, order string) (RefundRequest, error) {
	if _, err := readFulfilledPlatformPurchase(ctx, tx, provider, order); postgres.IsMissing(err) {
		return RefundRequest{}, postgres.ErrNotFound
	} else if err != nil {
		return RefundRequest{}, err
	}
	reversal, err := readPlatformPurchaseReversal(ctx, tx, provider, order)
	if err != nil {
		return RefundRequest{}, err
	}
	if reversal != nil {
		return RefundRequest{}, ErrOrderReversed
	}
	var request RefundRequest
	// A recheck after mismatched evidence still honors any possible dispatch.
	err = tx.QueryRowContext(ctx, `INSERT INTO platform_refund_requests (provider_key, order_id, status)
		VALUES ($1, $2, 'pending')
		ON CONFLICT (provider_key, order_id) DO UPDATE SET status = 'pending',
			requested_at = statement_timestamp(), updated_at = statement_timestamp(), next_attempt_at = statement_timestamp(),
			attempt_count = 0, lease_key = NULL, lease_until = NULL
		WHERE platform_refund_requests.status IN ('declined', 'evidence_mismatch')
		RETURNING status, requested_at, updated_at`, provider, order).Scan(&request.Status, &request.RequestedAt, &request.UpdatedAt)
	if postgres.IsMissing(err) {
		return RefundRequest{}, postgres.ErrConflict
	}
	return request, err
}

func confirmPlatformRefundRequest(ctx context.Context, tx *sql.Tx, provider, order string) error {
	_, err := tx.ExecContext(ctx, `UPDATE platform_refund_requests SET status = 'confirmed', updated_at = statement_timestamp(),
		lease_key = NULL, lease_until = NULL WHERE provider_key = $1 AND order_id = $2 AND status <> 'confirmed'`, provider, order)
	return err
}

type platformRefundClaim struct {
	provider, order, lease string
	attempt                int
	submitted              *time.Time
}

func (s *Purchases) claimPlatformRefundRequest(ctx context.Context, provider string) (platformRefundClaim, error) {
	claim := platformRefundClaim{provider: provider, lease: rand.Text()}
	err := s.db.QueryRowContext(ctx, `WITH due AS (
		SELECT order_id FROM platform_refund_requests WHERE provider_key = $1 AND status = 'pending'
			AND next_attempt_at <= statement_timestamp() AND (lease_until IS NULL OR lease_until <= statement_timestamp())
		ORDER BY next_attempt_at, order_id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE platform_refund_requests p SET lease_key = $2, lease_until = statement_timestamp() + INTERVAL '30 seconds',
		attempt_count = LEAST(p.attempt_count + 1, 64)
	FROM due WHERE p.provider_key = $1 AND p.order_id = due.order_id
	RETURNING p.order_id, p.attempt_count, p.submitted_at`, provider, claim.lease).
		Scan(&claim.order, &claim.attempt, &claim.submitted)
	return claim, err
}

func (s *Purchases) finishPlatformRefundAttempt(ctx context.Context, claim platformRefundClaim, status string) error {
	delay := 1 << min(claim.attempt, 6)
	_, err := s.db.ExecContext(ctx, `UPDATE platform_refund_requests SET status = $4, updated_at = statement_timestamp(),
		next_attempt_at = statement_timestamp() + make_interval(secs => $5::double precision),
		submitted_at = CASE WHEN $4 = 'declined' THEN NULL ELSE submitted_at END,
		lease_key = NULL, lease_until = NULL WHERE provider_key = $1 AND order_id = $2 AND lease_key = $3 AND status = 'pending'`,
		claim.provider, claim.order, claim.lease, status, delay)
	return err
}

func (s *Purchases) fencePlatformRefundDispatch(ctx context.Context, claim platformRefundClaim) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE platform_refund_requests SET submitted_at=statement_timestamp()
		WHERE provider_key=$1 AND order_id=$2 AND lease_key=$3 AND lease_until > statement_timestamp()
			AND status='pending' AND submitted_at IS NULL`, claim.provider, claim.order, claim.lease)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func verifiedRefundOrder(ctx context.Context, config SettlementProvider, purchase fulfilledPlatformPurchase, order string) (VerifiedOrder, error) {
	query, cancel := context.WithTimeout(ctx, platformRefundQueryTimeout)
	defer cancel()
	evidence, err := config.OrderVerifier.VerifyOrder(query, order)
	if err != nil {
		return VerifiedOrder{}, err
	}
	if !evidence.validSettlement() {
		return VerifiedOrder{}, ErrUnavailable
	}
	if !purchase.matches(order, evidence.Purchase) {
		return VerifiedOrder{}, errPlatformRefundEvidenceMismatch
	}
	return evidence, nil
}

func (s *Purchases) finishUnverifiedPlatformRefund(ctx context.Context, claim platformRefundClaim, evidenceErr error) error {
	status := RefundPending
	if errors.Is(evidenceErr, errPlatformRefundEvidenceMismatch) {
		status = RefundEvidenceMismatch
	}
	return s.finishPlatformRefundAttempt(ctx, claim, status)
}

// ProcessRefund advances one durable command per call. The
// merchant checks run outside a transaction while the claimed order is leased.
func (s *Purchases) ProcessRefund(ctx context.Context, config SettlementProvider) error {
	provider := config.Key
	if config.OrderVerifier == nil || config.RefundRequester == nil {
		return nil
	}
	claim, err := s.claimPlatformRefundRequest(ctx, provider)
	if postgres.IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	purchase, err := readFulfilledPlatformPurchase(ctx, s.db, provider, claim.order)
	if err != nil {
		return err
	}
	evidence, err := verifiedRefundOrder(ctx, config, purchase, claim.order)
	if err != nil {
		return s.finishUnverifiedPlatformRefund(ctx, claim, err)
	}
	if evidence.State != OrderPaid {
		_, err = s.ApplyOrderReport(ctx, provider, evidence)
		return err
	}
	if claim.submitted != nil {
		return s.finishPlatformRefundAttempt(ctx, claim, RefundPending)
	}
	// Persist intent before crossing the merchant boundary. A timeout or
	// process loss may occur after Steam accepts this POST but before the
	// settlement read reflects it. Follow-up attempts only read in that case.
	ready, err := s.fencePlatformRefundDispatch(ctx, claim)
	if err != nil || !ready {
		return err
	}
	send, cancel := context.WithTimeout(ctx, platformRefundQueryTimeout)
	err = config.RefundRequester.RequestRefund(send, claim.order)
	cancel()
	if !errors.Is(err, ErrMerchantDeclined) {
		return s.finishPlatformRefundAttempt(ctx, claim, RefundPending)
	}
	evidence, err = verifiedRefundOrder(ctx, config, purchase, claim.order)
	if err != nil {
		return s.finishUnverifiedPlatformRefund(ctx, claim, err)
	}
	if evidence.State == OrderPaid {
		return s.finishPlatformRefundAttempt(ctx, claim, RefundDeclined)
	}
	_, err = s.ApplyOrderReport(ctx, provider, evidence)
	return err
}

func (s *Purchases) RequestRefund(ctx context.Context, actor identity.Identity, access [32]byte,
	config SettlementProvider, order, request, reason string) (RefundRequest, error) {
	provider := config.Key
	return staff.RecordChangeWithFingerprint(ctx, s.db, actor, RefundPermission,
		request, "request_platform_refund", provider+"/"+order, reason, nil, nil, nil,
		func(tx *sql.Tx) (RefundRequest, error) {
			if config.RefundRequester == nil || config.OrderVerifier == nil {
				return RefundRequest{}, ErrUnavailable
			}
			return queuePlatformRefundRequest(ctx, tx, provider, order)
		}, func(tx *sql.Tx) error {
			if err := LockOrderTx(ctx, tx, provider, order); err != nil {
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
