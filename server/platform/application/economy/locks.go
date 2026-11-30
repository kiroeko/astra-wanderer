package economy

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

// Character ownership is fixed at creation. Resolve owners before taking any
// economy locks so account references are always locked ahead of characters.
func CharacterOwners(ctx context.Context, tx *sql.Tx, ids []string) (map[string]string, error) {
	owners := make(map[string]string, len(ids))
	for _, id := range ids {
		var owner string
		if err := tx.QueryRowContext(ctx, `SELECT account_id FROM characters WHERE id = $1`, id).Scan(&owner); err != nil {
			if postgres.IsMissing(err) {
				return nil, postgres.ErrNotFound
			}
			return nil, err
		}
		owners[id] = owner
	}
	return owners, nil
}

// Explicitly take the account share locks that notification or purchase foreign
// keys would otherwise acquire after the character locks. Profile changes and
// storage creates request exclusive locks in the same account ID order.
func LockAccounts(ctx context.Context, tx *sql.Tx, owners map[string]string, shared, exclusive []string) error {
	writeLock := make(map[string]bool, len(owners)+len(shared)+len(exclusive))
	for _, account := range owners {
		writeLock[account] = false
	}
	for _, account := range shared {
		writeLock[account] = false
	}
	for _, account := range exclusive {
		writeLock[account] = true
	}
	for _, account := range slices.Sorted(maps.Keys(writeLock)) {
		if writeLock[account] {
			if err := identity.LockAccounts(ctx, tx, account); err != nil {
				if postgres.IsMissing(err) {
					return postgres.ErrNotFound
				}
				return err
			}
			continue
		}
		var locked string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 FOR SHARE`, account).Scan(&locked); err != nil {
			if postgres.IsMissing(err) {
				return postgres.ErrNotFound
			}
			return err
		}
	}
	return nil
}

func LockCharacterOwners(ctx context.Context, tx *sql.Tx, ids []string, relatedAccounts ...string) (assets.LockedCharacters, map[string]string, error) {
	owners, err := CharacterOwners(ctx, tx, ids)
	if err != nil {
		return assets.LockedCharacters{}, nil, err
	}
	if err := LockAccounts(ctx, tx, owners, relatedAccounts, nil); err != nil {
		return assets.LockedCharacters{}, nil, err
	}
	writers, err := assets.LockCharactersTx(ctx, tx, ids)
	return writers, owners, err
}
