package tournaments

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	ErrCanceled = errors.New("The tournament was canceled.")
	ErrSettled  = errors.New("The tournament has settled.")
)

type Cancellation struct {
	ID         string    `json:"id"`
	CanceledAt time.Time `json:"canceled_at"`
}

func CancelTx(ctx context.Context, tx *sql.Tx, tournament string) (Cancellation, bool, error) {
	current, err := LockTx(ctx, tx, tournament, false)
	if err != nil {
		return Cancellation{}, false, err
	}
	if current.SettledAt != nil {
		return Cancellation{}, false, ErrSettled
	}
	receipt := Cancellation{ID: current.ID}
	if current.CanceledAt != nil {
		receipt.CanceledAt = *current.CanceledAt
		return receipt, false, nil
	}
	// Join, scoring and settlement lock this row first. The separate lifecycle
	// fence begins after the row lock so settlement does not wait on a callback
	// that needs that row while holding its own economy locks.
	if err := LockCancellationTx(ctx, tx, tournament, false); err != nil {
		return Cancellation{}, false, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE tournaments SET canceled_at = statement_timestamp()
		WHERE id = $1 RETURNING canceled_at`, tournament).Scan(&receipt.CanceledAt)
	return receipt, err == nil, err
}

func LockCancellationTx(ctx context.Context, tx *sql.Tx, tournament string, shared bool) error {
	lock := "pg_advisory_xact_lock"
	if shared {
		lock = "pg_advisory_xact_lock_shared"
	}
	_, err := tx.ExecContext(ctx, "SELECT "+lock+"(hashtextextended($1, 0))", "astra:tournament-cancel:"+tournament)
	return err
}
