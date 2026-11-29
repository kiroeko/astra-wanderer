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
	err := s.db.QueryRowContext(ctx, `WITH pending AS (
		SELECT account_id FROM account_deletions WHERE completed_at IS NULL AND retry_at <= statement_timestamp()
		ORDER BY retry_at, account_id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE account_deletions d SET retry_at = statement_timestamp() + INTERVAL '10 seconds'
	FROM pending WHERE d.account_id = pending.account_id RETURNING d.account_id`).Scan(&account)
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
		var found string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM account_deletions WHERE account_id = $1
			AND completed_at IS NULL FOR UPDATE`, account).Scan(&found)
		if postgres.IsMissing(err) {
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		if err := s.PurgeTx(ctx, tx, account); err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE account_deletions SET completed_at = statement_timestamp() WHERE account_id = $1`, account)
		return struct{}{}, err
	})
	return err
}

// PurgeTx completes the locked portion of cleanup in the receipt transaction.
func (s *Service) PurgeTx(ctx context.Context, tx *sql.Tx, account string) error {
	if s.effects.LockDependencies != nil {
		if err := s.effects.LockDependencies(ctx, tx, account); err != nil {
			return err
		}
	}
	if err := identity.LockAccountPendingDeletionForUpdate(ctx, tx, account); err != nil {
		if postgres.IsMissing(err) {
			return postgres.ErrNotFound
		}
		return err
	}
	if s.effects.Purge != nil {
		if err := s.effects.Purge(ctx, tx, account); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE account_id = $1`, account); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE id = $1`, account)
	return err
}

func (s *Service) PruneReceipts(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM account_deletions WHERE account_id IN (
		SELECT account_id FROM account_deletions WHERE completed_at <= statement_timestamp() - INTERVAL '30 days'
		ORDER BY completed_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}
