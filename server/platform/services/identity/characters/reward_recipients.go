package characters

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

// RewardRecipientsTx resolves durable reward subjects. Removed characters are
// skipped while unknown IDs reject the entire delivery.
func RewardRecipientsTx(ctx context.Context, tx *sql.Tx, ids []string) ([]string, map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT recipient.id, c.account_id, d.id IS NOT NULL
		FROM unnest($1::varchar[]) WITH ORDINALITY AS recipient(id, ord)
		LEFT JOIN characters c ON c.id = recipient.id
		LEFT JOIN deleted_characters d ON d.id = recipient.id ORDER BY recipient.ord`, ids)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	recipients := make([]string, 0, len(ids))
	owners := make(map[string]string, len(ids))
	for rows.Next() {
		var id string
		var owner sql.NullString
		var deleted bool
		if err := rows.Scan(&id, &owner, &deleted); err != nil {
			return nil, nil, err
		}
		if deleted {
			continue
		}
		if !owner.Valid {
			return nil, nil, postgres.ErrNotFound
		}
		recipients = append(recipients, id)
		owners[id] = owner.String
	}
	return recipients, owners, rows.Err()
}

func WasRetiredTx(ctx context.Context, tx *sql.Tx, character string) (bool, error) {
	var removed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deleted_characters WHERE id = $1)`, character).Scan(&removed)
	return removed, err
}
