package assets

import (
	"context"
	"database/sql"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

// Writer changes the assets of one character in the transaction that locked it.
// A cross-domain use case owns the transaction and rolls it back on error.
type Writer struct {
	tx        *sql.Tx
	character string
}

type LockedCharacters struct{ writers map[string]Writer }

func (locked LockedCharacters) For(character string) Writer { return locked.writers[character] }

// LockCharactersTx locks character rows in ID order. Acquire any enclosing
// account, room or competition locks before calling it.
func LockCharactersTx(ctx context.Context, tx *sql.Tx, ids []string) (LockedCharacters, error) {
	ordered := slices.Clone(ids)
	slices.Sort(ordered)
	writers := make(map[string]Writer, len(ordered))
	for _, id := range slices.Compact(ordered) {
		writer, err := LockCharacterTx(ctx, tx, id)
		if err != nil {
			return LockedCharacters{}, err
		}
		writers[id] = writer
	}
	return LockedCharacters{writers}, nil
}

func LockCharacterTx(ctx context.Context, tx *sql.Tx, character string) (Writer, error) {
	if tx == nil || character == "" {
		return Writer{}, ErrInvalid
	}
	var locked string
	err := tx.QueryRowContext(ctx, `SELECT id FROM characters WHERE id = $1 FOR UPDATE`, character).Scan(&locked)
	if postgres.IsMissing(err) {
		return Writer{}, postgres.ErrNotFound
	}
	if err != nil {
		return Writer{}, err
	}
	return Writer{tx: tx, character: locked}, nil
}

// Repository runs standalone asset commands for active characters. Caller
// authentication and authorization belong to the application using it.
type Repository struct {
	db       *sql.DB
	currency string
}

func NewRepository(db *sql.DB, primaryCurrency string) (*Repository, error) {
	if db == nil || !ValidCurrency(primaryCurrency) {
		return nil, ErrInvalid
	}
	return &Repository{db: db, currency: primaryCurrency}, nil
}

func (s *Repository) CreditReward(ctx context.Context, character, source, receipt string, credits WalletAmounts, item ItemStack) error {
	_, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		writer, err := lockActiveCharacterTx(ctx, tx, character)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writer.CreditReward(ctx, s.currency, source, receipt, credits, item)
	})
	return err
}

func (s *Repository) Spend(ctx context.Context, character, source, receipt string, costs WalletAmounts, item ItemStack) (bool, error) {
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (bool, error) {
		writer, err := lockActiveCharacterTx(ctx, tx, character)
		if err != nil {
			return false, err
		}
		return writer.Spend(ctx, s.currency, source, receipt, costs, item)
	})
}

func lockActiveCharacterTx(ctx context.Context, tx *sql.Tx, character string) (Writer, error) {
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT a.id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = $1 AND a.deletion_requested_at IS NULL FOR SHARE OF a`, character).Scan(&owner)
	if postgres.IsMissing(err) {
		return Writer{}, postgres.ErrNotFound
	}
	if err != nil {
		return Writer{}, err
	}
	return LockCharacterTx(ctx, tx, character)
}
