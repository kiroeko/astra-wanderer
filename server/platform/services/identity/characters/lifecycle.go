package characters

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
)

type RestoreSnapshot struct {
	ID, Name, Template string
	Save               json.RawMessage
}

// LockOwnedIDs locks existing character rows in ID order. The caller
// holds the owner account lock before restoring or removing its characters.
func LockOwnedIDs(ctx context.Context, tx *sql.Tx, account string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM characters WHERE account_id = $1 ORDER BY id FOR UPDATE`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RestoreSnapshots restores validated snapshots into the locked
// account and returns the local character ID for each archived ID.
func RestoreSnapshots(ctx context.Context, tx *sql.Tx, account string,
	snapshots []RestoreSnapshot) (map[string]string, error) {
	mapping := make(map[string]string, len(snapshots))
	if len(snapshots) == 0 {
		return mapping, nil
	}
	owned, err := LockOwnedIDs(ctx, tx, account)
	if err != nil {
		return nil, err
	}
	count := len(owned)
	mapped := make(map[string]bool, len(snapshots))
	for _, snapshot := range snapshots {
		// The name uses the collation of the unique constraint. A foreign
		// character ID cannot match a character belonging to this account.
		var id, template string
		err := tx.QueryRowContext(ctx, `SELECT id, template_key FROM characters WHERE account_id = $1
			AND (id = $2 OR name = $3) ORDER BY (id = $2) DESC LIMIT 1`,
			account, snapshot.ID, snapshot.Name).Scan(&id, &template)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if count >= MaxPerAccount {
				return nil, ErrConflict
			}
			id = rand.Text()
			_, err = tx.ExecContext(ctx, `INSERT INTO characters (id, account_id, name, template_key, save_data)
				VALUES ($1, $2, $3, $4, $5::jsonb)`, id, account, snapshot.Name, snapshot.Template, []byte(snapshot.Save))
			count++
		case err != nil:
			return nil, err
		default:
			if mapped[id] || template != snapshot.Template {
				return nil, ErrConflict
			}
			// Existing characters keep their name and identity. Advancing
			// the current revision invalidates pre-import save writers.
			_, err = tx.ExecContext(ctx, updateCharacterSave+` WHERE id = $2`, []byte(snapshot.Save), id)
		}
		if err != nil {
			switch sqlState(err) {
			case "22P05", "22003":
				return nil, ErrInvalid
			case "23505":
				return nil, ErrConflict
			}
			return nil, err
		}
		mapped[id] = true
		mapping[snapshot.ID] = id
	}
	return mapping, nil
}

// RecordDeletedIDs keeps tombstones for independently committed effects.
func RecordDeletedIDs(ctx context.Context, tx *sql.Tx, ids []string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO deleted_characters (id) SELECT unnest($1::varchar[]) ON CONFLICT (id) DO NOTHING`, ids)
	return err
}

// DeleteOwned deletes an account's character records in its purge transaction.
func DeleteOwned(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM characters WHERE account_id = $1`, account)
	return err
}
