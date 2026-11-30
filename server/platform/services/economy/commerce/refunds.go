package commerce

import (
	"context"
	"crypto/rand"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const (
	RefundPending          = "pending"
	RefundConfirmed        = "confirmed"
	RefundDeclined         = "declined"
	RefundEvidenceMismatch = "evidence_mismatch"
)

type RefundRequest struct {
	Status      string    `json:"status"`
	RequestedAt time.Time `json:"requested_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (w LockedOrder) QueueRefund(ctx context.Context) (RefundRequest, error) {
	if w.tx == nil {
		return RefundRequest{}, postgres.ErrInvalid
	}
	if _, err := ReadFulfillment(ctx, w.tx, w.provider, w.order); postgres.IsMissing(err) {
		return RefundRequest{}, postgres.ErrNotFound
	} else if err != nil {
		return RefundRequest{}, err
	}
	reversal, err := ReadReversal(ctx, w.tx, w.provider, w.order)
	if err != nil {
		return RefundRequest{}, err
	}
	if reversal != nil {
		return RefundRequest{}, ErrOrderReversed
	}
	var request RefundRequest
	// A recheck after mismatched evidence still honors any possible dispatch.
	err = w.tx.QueryRowContext(ctx, `INSERT INTO platform_refund_requests (provider_key, order_id, status)
		VALUES ($1, $2, 'pending')
		ON CONFLICT (provider_key, order_id) DO UPDATE SET status = 'pending',
			requested_at = statement_timestamp(), updated_at = statement_timestamp(), next_attempt_at = statement_timestamp(),
			attempt_count = 0, lease_key = NULL, lease_until = NULL
		WHERE platform_refund_requests.status IN ('declined', 'evidence_mismatch')
		RETURNING status, requested_at, updated_at`, w.provider, w.order).Scan(&request.Status, &request.RequestedAt, &request.UpdatedAt)
	if postgres.IsMissing(err) {
		return RefundRequest{}, postgres.ErrConflict
	}
	return request, err
}

func (w LockedOrder) confirmRefundRequest(ctx context.Context) error {
	_, err := w.tx.ExecContext(ctx, `UPDATE platform_refund_requests SET status = 'confirmed', updated_at = statement_timestamp(),
		lease_key = NULL, lease_until = NULL WHERE provider_key = $1 AND order_id = $2 AND status <> 'confirmed'`, w.provider, w.order)
	return err
}

// RefundClaim binds worker updates to the current dispatch lease.
type RefundClaim struct {
	db                     *sql.DB
	provider, order, lease string
	attempt                int
	submitted              *time.Time
}

func (c RefundClaim) Order() string   { return c.order }
func (c RefundClaim) Submitted() bool { return c.submitted != nil }

func ClaimRefund(ctx context.Context, db *sql.DB, provider string) (RefundClaim, error) {
	claim := RefundClaim{db: db, provider: provider, lease: rand.Text()}
	err := db.QueryRowContext(ctx, `WITH due AS (
		SELECT order_id FROM platform_refund_requests WHERE provider_key = $1 AND status = 'pending'
			AND next_attempt_at <= statement_timestamp() AND (lease_until IS NULL OR lease_until <= statement_timestamp())
		ORDER BY next_attempt_at, order_id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE platform_refund_requests p SET lease_key = $2, lease_until = statement_timestamp() + INTERVAL '30 seconds',
		attempt_count = LEAST(p.attempt_count + 1, 64)
	FROM due WHERE p.provider_key = $1 AND p.order_id = due.order_id
	RETURNING p.order_id, p.attempt_count, p.submitted_at`, provider, claim.lease).
		Scan(&claim.order, &claim.attempt, &claim.submitted)
	if err != nil {
		return RefundClaim{}, err
	}
	return claim, nil
}

func (c RefundClaim) Finish(ctx context.Context, status string) error {
	if c.db == nil || status != RefundPending && status != RefundDeclined && status != RefundEvidenceMismatch {
		return postgres.ErrInvalid
	}
	delay := 1 << min(c.attempt, 6)
	_, err := c.db.ExecContext(ctx, `UPDATE platform_refund_requests SET status = $4, updated_at = statement_timestamp(),
		next_attempt_at = statement_timestamp() + make_interval(secs => $5::double precision),
		submitted_at = CASE WHEN $4 = 'declined' THEN NULL ELSE submitted_at END,
		lease_key = NULL, lease_until = NULL WHERE provider_key = $1 AND order_id = $2 AND lease_key = $3 AND status = 'pending'`,
		c.provider, c.order, c.lease, status, delay)
	return err
}

func (c RefundClaim) MarkSubmitted(ctx context.Context) (bool, error) {
	if c.db == nil {
		return false, postgres.ErrInvalid
	}
	result, err := c.db.ExecContext(ctx, `UPDATE platform_refund_requests SET submitted_at=statement_timestamp()
		WHERE provider_key=$1 AND order_id=$2 AND lease_key=$3 AND lease_until > statement_timestamp()
			AND status='pending' AND submitted_at IS NULL`, c.provider, c.order, c.lease)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}
