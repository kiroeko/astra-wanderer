package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"strings"
	"time"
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
	return s.changeRelationship(ctx, sender, target, func(tx *sql.Tx, pair relationship) error {
		return requestFriend(ctx, tx, pair, sender, target)
	})
}

func requestFriend(ctx context.Context, tx *sql.Tx, pair relationship, sender, target string) error {
	if err := ensureUnblocked(ctx, tx, pair); err != nil {
		return err
	}
	friend, err := isFriend(ctx, tx, pair)
	if err != nil || friend {
		return err
	}
	var id, from string
	err = tx.QueryRowContext(ctx, `SELECT id, sender_id FROM friend_requests WHERE (sender_id = $1 AND target_id = $2)
		OR (sender_id = $3 AND target_id = $4) LIMIT 1`, sender, target, target, sender).Scan(&id, &from)
	if err == nil {
		if from != sender {
			return ErrConflict
		}
		return nil
	}
	if !IsMissing(err) {
		return err
	}
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM friend_requests WHERE sender_id = $1`, sender).Scan(&pending); err != nil {
		return err
	}
	if pending >= 50 {
		return ErrConflict
	}
	id = rand.Text()
	if _, err := tx.ExecContext(ctx, `INSERT INTO friend_requests (id, sender_id, target_id) VALUES ($1, $2, $3)`, id, sender, target); err != nil {
		return err
	}
	return notify(ctx, tx, target, "friend-request/"+id, "friend_request", map[string]string{"account_id": sender, "request_id": id})
}

func (s *Store) AcceptFriend(ctx context.Context, recipient, sender string) error {
	return s.changeRelationship(ctx, sender, recipient, func(tx *sql.Tx, pair relationship) error {
		if err := ensureUnblocked(ctx, tx, pair); err != nil {
			return err
		}
		friend, err := isFriend(ctx, tx, pair)
		if err != nil || friend {
			return err
		}
		var requestID string
		err = tx.QueryRowContext(ctx, `SELECT id FROM friend_requests WHERE sender_id = $1 AND target_id = $2`, sender, recipient).Scan(&requestID)
		if IsMissing(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		var count int
		for _, account := range []string{sender, recipient} {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM friendships WHERE first_id = $1 OR second_id = $2`, account, account).Scan(&count); err != nil {
				return err
			}
			if count >= 250 {
				return ErrConflict
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO friendships (first_id, second_id) VALUES ($1, $2)`, pair.first, pair.second); err != nil {
			return err
		}
		if err := removeFriendRequests(ctx, tx, pair); err != nil {
			return err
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
	if !pendingOnly {
		result, err := tx.ExecContext(ctx, `DELETE FROM friendships WHERE first_id = $1 AND second_id = $2`, pair.first, pair.second)
		channel := chatChannel{scope: "direct", key: pair.directChatKey()}
		if err := markLiveChange(ctx, tx, chatTopic(channel), result, err); err != nil {
			return err
		}
		if err := removePresenceFollows(ctx, tx, pair); err != nil {
			return err
		}
	}
	return removeFriendRequests(ctx, tx, pair)
}

func (s *Store) BlockAccount(ctx context.Context, account, target string) error {
	return s.changeRelationship(ctx, account, target, func(tx *sql.Tx, pair relationship) error {
		return blockAccount(ctx, tx, pair, account, target)
	})
}

func blockAccount(ctx context.Context, tx *sql.Tx, pair relationship, account, target string) error {
	var blocks int
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(bool_or(target_id = $2), FALSE)
		FROM account_blocks WHERE blocker_id = $1`, account, target).Scan(&blocks, &exists); err != nil {
		return err
	}
	if blocks >= 250 && !exists {
		return ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO account_blocks (blocker_id, target_id) VALUES ($1, $2)
		ON CONFLICT (blocker_id, target_id) DO NOTHING`, account, target); err != nil {
		return err
	}
	return removeFriendRelationship(ctx, tx, pair, false)
}

func (s *Store) UnblockAccount(ctx context.Context, account, target string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM account_blocks WHERE blocker_id = $1 AND target_id = $2`, account, target)
	return err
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
	var blocked bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM account_blocks WHERE (blocker_id = $1 AND target_id = $2)
		OR (blocker_id = $3 AND target_id = $4))`, pair.first, pair.second, pair.second, pair.first).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return ErrForbidden
	}
	return nil
}

func isFriend(ctx context.Context, db rowQuery, pair relationship) (bool, error) {
	var exists bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM friendships WHERE first_id = $1 AND second_id = $2)`,
		pair.first, pair.second).Scan(&exists)
	return exists, err
}

func removeFriendRequests(ctx context.Context, db *sql.Tx, pair relationship) error {
	_, err := db.ExecContext(ctx, `DELETE FROM friend_requests WHERE (sender_id = $1 AND target_id = $2)
		OR (sender_id = $3 AND target_id = $4)`, pair.first, pair.second, pair.second, pair.first)
	return err
}
