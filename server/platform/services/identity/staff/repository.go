package staff

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var (
	ErrInvalid   = errors.New("invalid request")
	ErrNotFound  = errors.New("record not found")
	ErrConflict  = errors.New("record already exists or has changed")
	ErrForbidden = identity.ErrForbidden
)

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func isMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func sqlState(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return ""
}

func validRevision(value string) bool { return len(value) == 26 && keys.Valid(value, 26) }

func LockManagedAccountTx(ctx context.Context, tx *sql.Tx, actor identity.Identity, target string) error {
	if target == actor.ID {
		return ErrForbidden
	}
	if err := identity.LockAccounts(ctx, tx, min(actor.ID, target), max(actor.ID, target)); err != nil {
		if isMissing(err) {
			return ErrNotFound
		}
		return err
	}
	var role, current identity.Role
	if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1`, target).Scan(&role); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT role FROM accounts WHERE id = $1`, actor.ID).Scan(&current); err != nil {
		return err
	}
	if current != actor.Role || current.Level() <= role.Level() {
		return ErrForbidden
	}
	return nil
}
