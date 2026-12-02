package assets

import (
	"context"
	"database/sql"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

// Writer changes the assets of one character in the transaction that locked it.
// The use case authorizes the operation before applying it.
type Writer struct {
	tx        *sql.Tx
	character string
	shared    bool
}

type LockedCharacters struct{ writers map[string]Writer }

func (locked LockedCharacters) For(character string) Writer { return locked.writers[character] }

// LockCharactersTx locks character rows in ID order. A use case with its own
// authority, such as room settlement, must first acquire its enclosing locks.
func LockCharactersTx(ctx context.Context, tx *sql.Tx, ids []string) (LockedCharacters, error) {
	if tx == nil {
		return LockedCharacters{}, ErrInvalid
	}
	writers := make(map[string]Writer, len(ids))
	ordered := make([]string, 0, 2*len(ids))
	for _, id := range ids {
		if id == "" {
			return LockedCharacters{}, ErrInvalid
		}
		if _, found := writers[id]; found {
			continue
		}
		owner, shared, err := InventoryOwner(ctx, tx, id)
		if err != nil {
			return LockedCharacters{}, err
		}
		ordered = append(ordered, id, owner)
		writers[id] = Writer{tx: tx, character: owner, shared: shared}
	}
	slices.Sort(ordered)
	for _, id := range slices.Compact(ordered) {
		var locked string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM characters WHERE id=$1 FOR UPDATE`, id).Scan(&locked); err != nil {
			if postgres.IsMissing(err) {
				err = postgres.ErrNotFound
			}
			return LockedCharacters{}, err
		}
	}
	return LockedCharacters{writers}, nil
}

// LockCharacterTx only locks the character row. The caller owns authorization
// and any account, room or result locks required for its operation.
func LockCharacterTx(ctx context.Context, tx *sql.Tx, character string) (Writer, error) {
	locked, err := LockCharactersTx(ctx, tx, []string{character})
	return locked.For(character), err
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
		writer, err := lockActiveCharacterTx(ctx, tx, character, "")
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writer.CreditReward(ctx, s.currency, source, receipt, credits, item)
	})
	return err
}

func (s *Repository) Spend(ctx context.Context, character, source, receipt string, costs WalletAmounts, item ItemStack) (bool, error) {
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (bool, error) {
		writer, err := lockActiveCharacterTx(ctx, tx, character, "")
		if err != nil {
			return false, err
		}
		return writer.Spend(ctx, s.currency, source, receipt, costs, item)
	})
}

// LockOwnedActiveCharacterTx checks an already authenticated account's
// ownership and locks its active account before locking the character.
func LockOwnedActiveCharacterTx(ctx context.Context, tx *sql.Tx, account, character string) (Writer, error) {
	if account == "" {
		return Writer{}, ErrInvalid
	}
	return lockActiveCharacterTx(ctx, tx, character, account)
}

func lockActiveCharacterTx(ctx context.Context, tx *sql.Tx, character, account string) (Writer, error) {
	if tx == nil || character == "" {
		return Writer{}, ErrInvalid
	}
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT a.id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = $1 AND ($2 = '' OR a.id = $2) AND a.deletion_requested_at IS NULL FOR SHARE OF a`, character, account).Scan(&owner)
	if postgres.IsMissing(err) {
		return Writer{}, postgres.ErrNotFound
	}
	if err != nil {
		return Writer{}, err
	}
	return LockCharacterTx(ctx, tx, character)
}
