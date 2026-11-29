package backend

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const accountDeletionWorkBudget = 8 * time.Second

// RunAccountDeletions resumes durable requests on any host. Claiming a job
// leaves a retry deadline, so an interrupted host cannot lose the request.
func (a *API) RunAccountDeletions(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		work, cancel := context.WithTimeout(ctx, accountDeletionWorkBudget)
		err := a.processAccountDeletion(work)
		cancel()
		if err != nil && !errors.Is(err, ErrAccountDeletionPending) && ctx.Err() == nil {
			a.logger.Warn("Account deletion delayed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *API) processAccountDeletion(ctx context.Context) error {
	var account string
	err := a.store.db.QueryRowContext(ctx, `WITH pending AS (
		SELECT account_id FROM account_deletions WHERE completed_at IS NULL AND retry_at <= statement_timestamp()
		ORDER BY retry_at, account_id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE account_deletions d SET retry_at = statement_timestamp() + INTERVAL '10 seconds'
	FROM pending WHERE d.account_id = pending.account_id RETURNING d.account_id`).Scan(&account)
	if IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := a.retireAccountRooms(ctx, account); err != nil {
		return err
	}
	_, err = InTx(ctx, a.store, func(tx *sql.Tx) (struct{}, error) {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM account_deletions WHERE account_id = $1
			AND completed_at IS NULL FOR UPDATE`, account).Scan(&id)
		if IsMissing(err) {
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		if err := a.store.purgeAccountData(ctx, tx, account, a.purgeGameData); err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE account_deletions SET completed_at = statement_timestamp() WHERE account_id = $1`, account)
		return struct{}{}, err
	})
	return err
}

func (s *Store) pruneAccountDeletionReceipts(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM account_deletions WHERE account_id IN (
		SELECT account_id FROM account_deletions WHERE completed_at <= statement_timestamp() - INTERVAL '30 days'
		ORDER BY completed_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}
