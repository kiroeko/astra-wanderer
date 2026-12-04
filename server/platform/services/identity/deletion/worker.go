package deletion

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

// Run resumes durable requests. A claim sets a retry deadline so interruption
// cannot strand a request. Every worker for a database uses the same effects.
func (s *Service) Run(ctx context.Context, logger *slog.Logger) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		work, cancel := context.WithTimeout(ctx, 8*time.Second)
		err := s.ProcessNext(work)
		cancel()
		if err != nil && !errors.Is(err, ErrPending) && ctx.Err() == nil {
			logger.Warn("Account deletion delayed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) ProcessNext(ctx context.Context) error {
	var account string
	var receipt []byte
	err := s.db.QueryRowContext(ctx, `WITH pending AS (
		SELECT request_hash FROM account_deletions WHERE account_id IS NOT NULL
		AND purge_after <= statement_timestamp() AND retry_at <= statement_timestamp()
		ORDER BY purge_after, retry_at, account_id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE account_deletions d SET retry_at = statement_timestamp() + INTERVAL '10 seconds'
	FROM pending WHERE d.request_hash = pending.request_hash RETURNING d.account_id, d.request_hash`).Scan(&account, &receipt)
	if postgres.IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.effects.Quiesce != nil {
		if err := s.effects.Quiesce(ctx, account); err != nil {
			return err
		}
	}
	_, err = postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		purged, err := s.purgeTx(ctx, tx, account)
		if err != nil || !purged {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE account_deletions SET completed_at = statement_timestamp()
			WHERE request_hash = $1`, receipt)
		return struct{}{}, err
	})
	return err
}

// PurgeTx completes the locked portion of cleanup in the receipt transaction.
func (s *Service) PurgeTx(ctx context.Context, tx *sql.Tx, account string) error {
	purged, err := s.purgeTx(ctx, tx, account)
	if err == nil && !purged {
		return postgres.ErrNotFound
	}
	return err
}

func (s *Service) purgeTx(ctx context.Context, tx *sql.Tx, account string) (bool, error) {
	if s.effects.LockDependencies != nil {
		if err := s.effects.LockDependencies(ctx, tx, account); err != nil {
			return false, err
		}
	}
	if err := identity.LockAccountPendingDeletionForUpdate(ctx, tx, account); err != nil {
		if postgres.IsMissing(err) {
			return false, nil
		}
		return false, err
	}
	if s.effects.Purge != nil {
		if err := s.effects.Purge(ctx, tx, account); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE account_id = $1`, account); err != nil {
		return false, err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE id = $1`, account)
	return err == nil, err
}

func (s *Service) PruneReceipts(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM account_deletions WHERE request_hash IN (
		SELECT request_hash FROM account_deletions WHERE account_id IS NULL
		AND COALESCE(completed_at, cancelled_at) <= statement_timestamp() - INTERVAL '720 hours'
		ORDER BY COALESCE(completed_at, cancelled_at) LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}
