package backend

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

type PublicAccount struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Online      bool   `json:"online"`
}

type FriendRequest struct {
	ID        string    `json:"id"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type PublicCharacter struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *Store) FriendCharacters(ctx context.Context, viewer, friend string) ([]PublicCharacter, error) {
	if !ValidKey(friend, 64) || viewer == friend {
		return nil, ErrInvalid
	}
	pair := orderedPair(viewer, friend)
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.name FROM characters c
		JOIN friendships f ON f.first_id = $1 AND f.second_id = $2
		WHERE c.account_id = $3 ORDER BY c.created_at, c.id`, pair.first, pair.second, friend)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]PublicCharacter, 0, maxCharactersPerAccount)
	for rows.Next() {
		var item PublicCharacter
		if err := rows.Scan(&item.ID, &item.Name); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

const onlineSQL = `EXISTS (SELECT 1 FROM account_presence p JOIN auth_sessions ss ON p.session_id = ss.id
	WHERE p.account_id = a.id AND p.expires_at > statement_timestamp() AND ss.revoked_at IS NULL
	AND ss.scope = 'game' AND ss.access_expires > statement_timestamp())`

const notBlockedSQL = `NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id = a.id AND b.target_id = $1)
	OR (b.blocker_id = $1 AND b.target_id = a.id))`

func (s *Store) SearchAccounts(ctx context.Context, viewer, name string) ([]PublicAccount, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return nil, ErrInvalid
	}
	return s.listAccounts(ctx, `SELECT a.id, a.display_name, `+onlineSQL+` FROM accounts a
		WHERE a.id <> $1 AND strpos(lower(a.display_name COLLATE "und-x-icu"), lower($2 COLLATE "und-x-icu")) > 0
		AND `+notBlockedSQL+` ORDER BY a.display_name, a.id LIMIT 30`,
		viewer, name)
}

func (s *Store) Friends(ctx context.Context, viewer string) ([]PublicAccount, error) {
	return s.listAccounts(ctx, `SELECT a.id, a.display_name, `+onlineSQL+` FROM friendships f
		JOIN accounts a ON a.id = CASE WHEN f.first_id = $1 THEN f.second_id ELSE f.first_id END
		WHERE f.first_id = $1 OR f.second_id = $1 ORDER BY a.display_name, a.id`, viewer)
}

func (s *Store) Blocks(ctx context.Context, viewer string) ([]PublicAccount, error) {
	return s.listAccounts(ctx, `SELECT a.id, a.display_name, FALSE FROM account_blocks b
		JOIN accounts a ON a.id = b.target_id WHERE b.blocker_id = $1 ORDER BY a.display_name, a.id`, viewer)
}

func (s *Store) listAccounts(ctx context.Context, query string, args ...any) ([]PublicAccount, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]PublicAccount, 0)
	for rows.Next() {
		var item PublicAccount
		if err := rows.Scan(&item.ID, &item.DisplayName, &item.Online); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

func (s *Store) FriendRequests(ctx context.Context, account string) ([]FriendRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.id, f.sender_id, f.target_id, a.display_name, f.created_at
		FROM friend_requests f JOIN accounts a ON a.id = CASE WHEN f.sender_id = $1 THEN f.target_id ELSE f.sender_id END
		WHERE f.sender_id = $1 OR f.target_id = $1 ORDER BY f.created_at DESC, f.id LIMIT 100`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]FriendRequest, 0)
	for rows.Next() {
		var item FriendRequest
		if err := rows.Scan(&item.ID, &item.From, &item.To, &item.Name, &item.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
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
	return notify(ctx, tx, target, "friend-request/"+id, "friend_request", map[string]string{"account_id": sender, "request_id": id})
}

func (s *Store) AcceptFriend(ctx context.Context, recipient, sender string) error {
	return s.changeRelationship(ctx, sender, recipient, func(tx *sql.Tx, _ relationship) error {
		requestID, err := relationships.Accept(ctx, tx, sender, recipient)
		if err != nil || requestID == "" {
			return relationshipError(err)
		}
		return notify(ctx, tx, sender, "friend-accepted/"+requestID, "friend_accepted", map[string]string{"account_id": recipient})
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

func lockAccounts(ctx context.Context, tx *sql.Tx, orderedIDs ...string) error {
	// Account mutations never move the primary key. Keep foreign-key inserts
	// (such as inbox notifications) compatible with these ordered row locks.
	for _, id := range orderedIDs {
		var found string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL
			FOR NO KEY UPDATE`, id).Scan(&found); err != nil {
			if IsMissing(err) {
				return ErrNotFound
			}
			return err
		}
	}
	return nil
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
