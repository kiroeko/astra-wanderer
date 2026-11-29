package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

type PublicAccount = relationships.PublicAccount
type FriendRequest = relationships.FriendRequest
type PublicCharacter = relationships.PublicCharacter

func (s *Store) FriendCharacters(ctx context.Context, viewer, friend string) ([]PublicCharacter, error) {
	characters, err := relationships.FriendCharacters(ctx, s.db, viewer, friend)
	return characters, relationshipError(err)
}

const onlineSQL = `EXISTS (SELECT 1 FROM account_presence p JOIN auth_sessions ss ON p.session_id = ss.id
	WHERE p.account_id = a.id AND p.expires_at > statement_timestamp() AND ss.revoked_at IS NULL
	AND ss.scope = 'game' AND ss.access_expires > statement_timestamp())`

const notBlockedSQL = `NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id = a.id AND b.target_id = $1)
	OR (b.blocker_id = $1 AND b.target_id = a.id))`

func (s *Store) SearchAccounts(ctx context.Context, viewer, name string) ([]PublicAccount, error) {
	accounts, err := relationships.SearchAccounts(ctx, s.db, viewer, name)
	return accounts, relationshipError(err)
}

func (s *Store) Friends(ctx context.Context, viewer string) ([]PublicAccount, error) {
	return relationships.Friends(ctx, s.db, viewer)
}

func (s *Store) Blocks(ctx context.Context, viewer string) ([]PublicAccount, error) {
	return relationships.Blocks(ctx, s.db, viewer)
}

func (s *Store) FriendRequests(ctx context.Context, account string) ([]FriendRequest, error) {
	return relationships.FriendRequests(ctx, s.db, account)
}

func (s *Store) RequestFriend(ctx context.Context, sender, target string) error {
	return s.changeRelationship(ctx, sender, target, func(tx *sql.Tx, _ relationship) error {
		return requestFriend(ctx, tx, sender, target)
	})
}

func requestFriend(ctx context.Context, tx *sql.Tx, sender, target string) error {
	id, err := relationships.Request(ctx, tx, sender, target)
	if err != nil || id == "" {
		return relationshipError(err)
	}
	return inbox.NotifyTx(ctx, tx, target, "friend-request/"+id, "friend_request", map[string]string{"account_id": sender, "request_id": id})
}

func (s *Store) AcceptFriend(ctx context.Context, recipient, sender string) error {
	return s.changeRelationship(ctx, sender, recipient, func(tx *sql.Tx, _ relationship) error {
		requestID, err := relationships.Accept(ctx, tx, sender, recipient)
		if err != nil || requestID == "" {
			return relationshipError(err)
		}
		return inbox.NotifyTx(ctx, tx, sender, "friend-accepted/"+requestID, "friend_accepted", map[string]string{"account_id": recipient})
	})
}

func (s *Store) RemoveFriend(ctx context.Context, account, other string, pendingOnly bool) error {
	return s.changeRelationship(ctx, account, other, func(tx *sql.Tx, pair relationship) error {
		return removeFriendRelationship(ctx, tx, pair, pendingOnly)
	})
}

func removeFriendRelationship(ctx context.Context, tx *sql.Tx, pair relationship, pendingOnly bool) error {
	removed, err := relationships.Remove(ctx, tx, pair.first, pair.second, pendingOnly)
	if err != nil || pendingOnly {
		return err
	}
	return publishFriendRemoval(ctx, tx, pair, removed)
}

func publishFriendRemoval(ctx context.Context, tx *sql.Tx, pair relationship, removed bool) error {
	if removed {
		channel := chatChannel{scope: "direct", key: pair.directChatKey()}
		if err := markLive(ctx, tx, chatTopic(channel)); err != nil {
			return err
		}
	}
	return removePresenceFollows(ctx, tx, pair)
}

func (s *Store) BlockAccount(ctx context.Context, account, target string) error {
	return s.changeRelationship(ctx, account, target, func(tx *sql.Tx, pair relationship) error {
		return blockAccount(ctx, tx, pair, account, target)
	})
}

func blockAccount(ctx context.Context, tx *sql.Tx, pair relationship, account, target string) error {
	removed, err := relationships.Block(ctx, tx, account, target)
	if err != nil {
		return relationshipError(err)
	}
	return publishFriendRemoval(ctx, tx, pair, removed)
}

func (s *Store) UnblockAccount(ctx context.Context, account, target string) error {
	return relationships.Unblock(ctx, s.db, account, target)
}

type relationship struct{ first, second string }

func orderedPair(left, right string) relationship {
	return relationship{min(left, right), max(left, right)}
}

func (pair relationship) directChatKey() string {
	return pair.first + "/" + pair.second
}

func (s *Store) changeRelationship(ctx context.Context, account, target string, change func(*sql.Tx, relationship) error) error {
	if account == target || !ValidKey(target, 64) {
		return ErrInvalid
	}
	pair := orderedPair(account, target)
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, change(tx, pair)
	})
	return err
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

func relationshipError(err error) error {
	switch err {
	case relationships.ErrInvalid:
		return ErrInvalid
	case relationships.ErrBlocked:
		return ErrForbidden
	case relationships.ErrConflict:
		return ErrConflict
	case relationships.ErrNotFound:
		return ErrNotFound
	default:
		return err
	}
}
