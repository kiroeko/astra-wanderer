package relationships

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const MaxBatchTargets = 64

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

func FriendCharacters(ctx context.Context, db *sql.DB, viewer, friend string) ([]PublicCharacter, error) {
	if !keys.Valid(friend, 64) || viewer == friend {
		return nil, ErrInvalid
	}
	rows, err := db.QueryContext(ctx, `SELECT c.id, c.name FROM characters c
		JOIN friendships f ON f.first_id = $1 AND f.second_id = $2
		WHERE c.account_id = $3 ORDER BY c.created_at, c.id`, min(viewer, friend), max(viewer, friend), friend)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]PublicCharacter, 0)
	for rows.Next() {
		var item PublicCharacter
		if err := rows.Scan(&item.ID, &item.Name); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

func onlineSQL(connectedOnly bool) string {
	if connectedOnly {
		return `EXISTS (SELECT 1 FROM online_game_presence p WHERE p.account_id = a.id AND p.in_game)`
	}
	return `EXISTS (SELECT 1 FROM online_game_presence p WHERE p.account_id = a.id)`
}

const notBlockedSQL = `NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id = a.id AND b.target_id = $1)
	OR (b.blocker_id = $1 AND b.target_id = a.id))`

func SearchAccounts(ctx context.Context, db *sql.DB, viewer, name string, connectedOnly bool) ([]PublicAccount, error) {
	name = strings.TrimSpace(name)
	if !keys.ValidDisplayName(name) {
		return nil, ErrInvalid
	}
	return listAccounts(ctx, db, `SELECT a.id, a.display_name, `+onlineSQL(connectedOnly)+` FROM accounts a
		WHERE a.id <> $1 AND strpos(lower(a.display_name COLLATE "und-x-icu"), lower($2 COLLATE "und-x-icu")) > 0
		AND `+notBlockedSQL+` ORDER BY a.display_name, a.id LIMIT 30`,
		viewer, name)
}

func Friends(ctx context.Context, db *sql.DB, viewer string, connectedOnly bool) ([]PublicAccount, error) {
	return listAccounts(ctx, db, `SELECT a.id, a.display_name, `+onlineSQL(connectedOnly)+` FROM friendships f
		JOIN accounts a ON a.id = CASE WHEN f.first_id = $1 THEN f.second_id ELSE f.first_id END
		WHERE f.first_id = $1 OR f.second_id = $1 ORDER BY a.display_name, a.id`, viewer)
}

func Blocks(ctx context.Context, db *sql.DB, viewer string) ([]PublicAccount, error) {
	return listAccounts(ctx, db, `SELECT a.id, a.display_name, FALSE FROM account_blocks b
		JOIN accounts a ON a.id = b.target_id WHERE b.blocker_id = $1 ORDER BY a.display_name, a.id`, viewer)
}

func listAccounts(ctx context.Context, db Queryer, query string, args ...any) ([]PublicAccount, error) {
	rows, err := db.QueryContext(ctx, query, args...)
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

func FriendRequests(ctx context.Context, db *sql.DB, account string) ([]FriendRequest, error) {
	rows, err := db.QueryContext(ctx, `SELECT f.id, f.sender_id, f.target_id, a.display_name, f.created_at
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

// LookupPublicAccounts returns visible player accounts once, in first-requested order.
func LookupPublicAccounts(ctx context.Context, db *sql.DB, viewer string, targets []string, connectedOnly bool) ([]PublicAccount, error) {
	if len(targets) == 0 || len(targets) > MaxBatchTargets {
		return nil, ErrInvalid
	}
	for _, id := range targets {
		if !keys.Valid(id, 64) {
			return nil, ErrInvalid
		}
	}
	return listAccounts(ctx, db, `SELECT a.id, a.display_name, `+onlineSQL(connectedOnly)+`
		FROM (SELECT id, min(position) AS position FROM unnest($2::varchar[])
			WITH ORDINALITY AS requested(id, position) GROUP BY id) wanted
		JOIN accounts a ON a.id = wanted.id
		WHERE a.role = 'player' AND a.deletion_requested_at IS NULL
			AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
			AND `+notBlockedSQL+` ORDER BY wanted.position`, viewer, targets)
}
