package backend

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

// SetFriendMetadata replaces the private JSON object the account owns on
// an accepted friendship. An empty object clears that side.
func (s *Store) SetFriendMetadata(ctx context.Context, account, friend string, metadata json.RawMessage) error {
	if !ValidKey(account, 64) {
		return ErrInvalid
	}
	value, err := relationships.ParseMetadata(metadata)
	if err != nil {
		return relationshipError(err)
	}
	return s.changeRelationship(ctx, account, friend, func(tx *sql.Tx, _ relationship) error {
		return relationshipError(relationships.SetMetadata(ctx, tx, account, friend, value))
	})
}
