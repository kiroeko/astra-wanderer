package backend

import (
	"context"
	"database/sql"

	relationshipapp "github.com/kiroeko/astra-wanderer/server/platform/application/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

type PublicAccount = relationships.PublicAccount
type FriendRequest = relationships.FriendRequest
type PublicCharacter = relationships.PublicCharacter

func (s *Store) FriendCharacters(ctx context.Context, viewer, friend string) ([]PublicCharacter, error) {
	characters, err := relationships.FriendCharacters(ctx, s.db, viewer, friend)
	return characters, relationshipError(err)
}

const onlineSQL = `EXISTS (SELECT 1 FROM online_game_presence p WHERE p.account_id = a.id)`

const notBlockedSQL = `NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id = a.id AND b.target_id = $1)
	OR (b.blocker_id = $1 AND b.target_id = a.id))`

type relationship struct{ first, second string }

func orderedPair(left, right string) relationship {
	return relationship{min(left, right), max(left, right)}
}

func (pair relationship) directChatKey() string {
	return pair.first + "/" + pair.second
}

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func ensureUnblocked(ctx context.Context, db rowQuery, pair relationship) error {
	return relationshipError(relationships.RequireUnblocked(ctx, db, pair.first, pair.second))
}

func isFriend(ctx context.Context, db rowQuery, pair relationship) (bool, error) {
	return relationships.IsFriend(ctx, db, pair.first, pair.second)
}

func relationshipError(err error) error { return relationshipapp.DomainError(err) }

func publishFriendRemoval(ctx context.Context, tx *sql.Tx, pair relationship, removed bool) error {
	if removed {
		if err := admission.RevokeMapFriendVisitsTx(ctx, tx, pair.first, pair.second); err != nil {
			return err
		}
		channel := chatChannel{scope: "direct", key: pair.directChatKey()}
		if err := markLive(ctx, tx, chatTopic(channel)); err != nil {
			return err
		}
	}
	return removePresenceFollows(ctx, tx, pair)
}
