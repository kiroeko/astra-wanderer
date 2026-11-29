package relationships

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/jsondoc"
)

const (
	MaxFriendMetadataBytes = 4 * 1024
	MaxFriendMetadataDepth = 60
)

// Metadata holds a validated private JSON object for one side of a friendship.
type Metadata struct {
	object string
}

func ParseMetadata(metadata json.RawMessage) (Metadata, error) {
	if len(metadata) > MaxFriendMetadataBytes || !utf8.Valid(metadata) {
		return Metadata{}, ErrInvalid
	}
	var value bytes.Buffer
	if json.Compact(&value, metadata) != nil || value.Bytes()[0] != '{' ||
		!jsondoc.ValidDepth(value.Bytes(), MaxFriendMetadataDepth) {
		return Metadata{}, ErrInvalid
	}
	return Metadata{object: value.String()}, nil
}

// SetMetadata updates the owner's side. The caller holds the ordered account locks.
func SetMetadata(ctx context.Context, tx *sql.Tx, account, friend string, value Metadata) error {
	if value.object == "" {
		return ErrInvalid
	}
	result, err := tx.ExecContext(ctx, `UPDATE friendships f SET
		first_metadata = CASE WHEN f.first_id = $3 THEN $4::jsonb ELSE f.first_metadata END,
		second_metadata = CASE WHEN f.second_id = $3 THEN $4::jsonb ELSE f.second_metadata END
		WHERE f.first_id = $1 AND f.second_id = $2 AND NOT EXISTS (
			SELECT 1 FROM account_blocks b WHERE (b.blocker_id = $1 AND b.target_id = $2)
				OR (b.blocker_id = $2 AND b.target_id = $1))`, min(account, friend), max(account, friend), account, value.object)
	switch sqlState(err) {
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
}

func sqlState(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return ""
}
