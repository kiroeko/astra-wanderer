package characters

import (
	"context"
	"database/sql"
)

// RewardRecipientsTx resolves recipients from a trusted, committed room
// result. A character removed before delivery has no inventory to credit.
// Lock owners in ID order ahead of the subsequent character locks.
func RewardRecipientsTx(ctx context.Context, tx *sql.Tx, ids []string) ([]string, map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.id, c.account_id FROM characters c
		JOIN accounts a ON a.id = c.account_id WHERE c.id = ANY($1::varchar[])
		ORDER BY a.id, c.id FOR SHARE OF a`, ids)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	recipients := make([]string, 0, len(ids))
	owners := make(map[string]string, len(ids))
	for rows.Next() {
		var id, owner string
		if err := rows.Scan(&id, &owner); err != nil {
			return nil, nil, err
		}
		recipients = append(recipients, id)
		owners[id] = owner
	}
	return recipients, owners, rows.Err()
}

// ExistingIDsTx fences a concurrent purge while a durable effect inserts
// rows with character foreign keys.
func ExistingIDsTx(ctx context.Context, tx *sql.Tx, ids []string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM characters
		WHERE id = ANY($1::varchar[]) ORDER BY id FOR KEY SHARE`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := make(map[string]bool, len(ids))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		found[id] = true
	}
	return found, rows.Err()
}
