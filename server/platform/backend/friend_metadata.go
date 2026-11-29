package backend

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/jsondoc"
)

const (
	maxFriendMetadataBytes = 4 * 1024
	maxFriendMetadataDepth = 60
)

// SetFriendMetadata replaces the private JSON object the account owns on
// an accepted friendship. An empty object clears that side.
func (s *Store) SetFriendMetadata(ctx context.Context, account, friend string, metadata json.RawMessage) error {
	if !ValidKey(account, 64) || len(metadata) > maxFriendMetadataBytes || !utf8.Valid(metadata) {
		return ErrInvalid
	}
	var value bytes.Buffer
	if json.Compact(&value, metadata) != nil || value.Bytes()[0] != '{' ||
		!jsondoc.ValidDepth(value.Bytes(), maxFriendMetadataDepth) {
		return ErrInvalid
	}
	return s.changeRelationship(ctx, account, friend, func(tx *sql.Tx, pair relationship) error {
		result, err := tx.ExecContext(ctx, `UPDATE friendships f SET
			first_metadata = CASE WHEN f.first_id = $3 THEN $4::jsonb ELSE f.first_metadata END,
			second_metadata = CASE WHEN f.second_id = $3 THEN $4::jsonb ELSE f.second_metadata END
			WHERE f.first_id = $1 AND f.second_id = $2 AND NOT EXISTS (
				SELECT 1 FROM account_blocks b WHERE (b.blocker_id = $1 AND b.target_id = $2)
					OR (b.blocker_id = $2 AND b.target_id = $1))`, pair.first, pair.second, account, value.String())
		switch SQLState(err) {
		case "22P02", "22P05", "22003", "23514":
			return ErrInvalid
		}
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err == nil && changed == 0 {
			return ErrNotFound
		}
		return err
	})
}
