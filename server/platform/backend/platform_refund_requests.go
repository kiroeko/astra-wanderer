package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

const (
	refundPlatformPurchasePermission = "purchases.refund"
	platformRefundPending            = "pending"
	platformRefundConfirmed          = "confirmed"
	platformRefundDeclined           = "declined"
	platformRefundEvidenceMismatch   = "evidence_mismatch"
	platformRefundQueryTimeout       = 4 * time.Second
)

var (
	errPlatformRefundDeclined         = errors.New("merchant declined refund")
	errPlatformRefundEvidenceMismatch = errors.New("merchant refund evidence mismatched")
)

type platformRefundRequest struct {
	Status      string    `json:"status"`
	RequestedAt time.Time `json:"requested_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (a *API) requestOperatorPlatformRefund(w http.ResponseWriter, r *http.Request, actor Identity) error {
	provider, order := r.PathValue("provider"), r.PathValue("order")
	if !ValidKey(provider, 24) || !ValidKey(order, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if err := a.authorizeOperator(r.Context(), actor, "purchases.read"); err != nil {
		return err
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	receipt, err := recordOperatorChange(ctx, a.store, actor, refundPlatformPurchasePermission,
		r.Header.Get("Idempotency-Key"), "request_platform_refund", provider+"/"+order, input.Reason, nil,
		func(tx *sql.Tx) (platformRefundRequest, error) {
			config := a.platforms[provider]
			if config.RefundRequester == nil || config.OrderVerifier == nil {
				return platformRefundRequest{}, errPlatformUnavailable
			}
			return queuePlatformRefundRequest(ctx, tx, provider, order)
		}, func(tx *sql.Tx) error {
			if err := lockPlatformOrder(ctx, tx, provider, order); err != nil {
				return err
			}
			if err := lockAccounts(ctx, tx, actor.ID); err != nil {
				return err
			}
			if err := requireOperatorPermissions(ctx, tx, actor, "purchases.read", refundPlatformPurchasePermission); err != nil {
				return err
			}
			return lockAccessSession(ctx, tx, actor, access)
		})
	return Respond(w, receipt, err)
}

func queuePlatformRefundRequest(ctx context.Context, tx *sql.Tx, provider, order string) (platformRefundRequest, error) {
	if _, err := readFulfilledPlatformPurchase(ctx, tx, provider, order); IsMissing(err) {
		return platformRefundRequest{}, ErrNotFound
	} else if err != nil {
		return platformRefundRequest{}, err
	}
	reversal, err := readPlatformPurchaseReversal(ctx, tx, provider, order)
	if err != nil {
		return platformRefundRequest{}, err
	}
	if reversal != nil {
		return platformRefundRequest{}, errPlatformOrderReversed
	}
	var request platformRefundRequest
	// A recheck after mismatched evidence still honors any possible dispatch.
	err = tx.QueryRowContext(ctx, `INSERT INTO platform_refund_requests (provider_key, order_id, status)
		VALUES ($1, $2, 'pending')
		ON CONFLICT (provider_key, order_id) DO UPDATE SET status = 'pending',
			requested_at = statement_timestamp(), updated_at = statement_timestamp(), next_attempt_at = statement_timestamp(),
			attempt_count = 0, lease_key = NULL, lease_until = NULL
		WHERE platform_refund_requests.status IN ('declined', 'evidence_mismatch')
		RETURNING status, requested_at, updated_at`, provider, order).Scan(&request.Status, &request.RequestedAt, &request.UpdatedAt)
	if IsMissing(err) {
		return platformRefundRequest{}, ErrConflict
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

func (s *Store) claimPlatformRefundRequest(ctx context.Context, provider string) (platformRefundClaim, error) {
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

func (s *Store) finishPlatformRefundAttempt(ctx context.Context, claim platformRefundClaim, status string) error {
	delay := 1 << min(claim.attempt, 6)
	_, err := s.db.ExecContext(ctx, `UPDATE platform_refund_requests SET status = $4, updated_at = statement_timestamp(),
		next_attempt_at = statement_timestamp() + make_interval(secs => $5::double precision),
		submitted_at = CASE WHEN $4 = 'declined' THEN NULL ELSE submitted_at END,
		lease_key = NULL, lease_until = NULL WHERE provider_key = $1 AND order_id = $2 AND lease_key = $3 AND status = 'pending'`,
		claim.provider, claim.order, claim.lease, status, delay)
	return err
}

func (s *Store) fencePlatformRefundDispatch(ctx context.Context, claim platformRefundClaim) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE platform_refund_requests SET submitted_at=statement_timestamp()
		WHERE provider_key=$1 AND order_id=$2 AND lease_key=$3 AND lease_until > statement_timestamp()
			AND status='pending' AND submitted_at IS NULL`, claim.provider, claim.order, claim.lease)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func verifiedRefundOrder(ctx context.Context, config PlatformConfig, purchase fulfilledPlatformPurchase, order string) (VerifiedPlatformOrder, error) {
	query, cancel := context.WithTimeout(ctx, platformRefundQueryTimeout)
	defer cancel()
	evidence, err := config.OrderVerifier.VerifyOrder(query, order)
	if err != nil {
		return VerifiedPlatformOrder{}, err
	}
	if !evidence.validSettlement() {
		return VerifiedPlatformOrder{}, errPlatformUnavailable
	}
	if !purchase.matches(order, evidence.Purchase) {
		return VerifiedPlatformOrder{}, errPlatformRefundEvidenceMismatch
	}
	return evidence, nil
}

func (s *Store) finishUnverifiedPlatformRefund(ctx context.Context, claim platformRefundClaim, evidenceErr error) error {
	status := platformRefundPending
	if errors.Is(evidenceErr, errPlatformRefundEvidenceMismatch) {
		status = platformRefundEvidenceMismatch
	}
	return s.finishPlatformRefundAttempt(ctx, claim, status)
}

// ProcessPlatformRefundRequests advances one durable command per call. The
// merchant checks run outside a transaction while the claimed order is leased.
func (a *API) ProcessPlatformRefundRequests(ctx context.Context, provider string) error {
	config := a.platforms[provider]
	if config.OrderVerifier == nil || config.RefundRequester == nil {
		return nil
	}
	claim, err := a.store.claimPlatformRefundRequest(ctx, provider)
	if IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	purchase, err := readFulfilledPlatformPurchase(ctx, a.store.db, provider, claim.order)
	if err != nil {
		return err
	}
	evidence, err := verifiedRefundOrder(ctx, config, purchase, claim.order)
	if err != nil {
		return a.store.finishUnverifiedPlatformRefund(ctx, claim, err)
	}
	if evidence.State != PlatformOrderPaid {
		_, err = a.store.ApplyPlatformOrderReport(ctx, provider, evidence)
		return err
	}
	if claim.submitted != nil {
		return a.store.finishPlatformRefundAttempt(ctx, claim, platformRefundPending)
	}
	// Persist intent before crossing the merchant boundary. A timeout or
	// process loss may occur after Steam accepts this POST but before the
	// settlement read reflects it. Follow-up attempts only read in that case.
	ready, err := a.store.fencePlatformRefundDispatch(ctx, claim)
	if err != nil || !ready {
		return err
	}
	send, cancel := context.WithTimeout(ctx, platformRefundQueryTimeout)
	err = config.RefundRequester.RequestRefund(send, claim.order)
	cancel()
	if !errors.Is(err, errPlatformRefundDeclined) {
		return a.store.finishPlatformRefundAttempt(ctx, claim, platformRefundPending)
	}
	evidence, err = verifiedRefundOrder(ctx, config, purchase, claim.order)
	if err != nil {
		return a.store.finishUnverifiedPlatformRefund(ctx, claim, err)
	}
	if evidence.State == PlatformOrderPaid {
		return a.store.finishPlatformRefundAttempt(ctx, claim, platformRefundDeclined)
	}
	_, err = a.store.ApplyPlatformOrderReport(ctx, provider, evidence)
	return err
}
