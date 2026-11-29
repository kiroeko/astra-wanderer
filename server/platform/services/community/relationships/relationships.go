// Package relationships owns friendship, invitation, and block data.
// Callers lock affected accounts in order and stage cross-domain side effects
// in the same transaction as the relationship change.
package relationships

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
)

var (
	ErrInvalid  = errors.New("invalid relationship input")
	ErrBlocked  = errors.New("the accounts are blocked")
	ErrConflict = errors.New("relationship limit or conflicting request")
	ErrNotFound = errors.New("relationship not found")
)

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func RequireUnblocked(ctx context.Context, db rowQuery, left, right string) error {
	var blocked bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM account_blocks WHERE (blocker_id = $1 AND target_id = $2)
		OR (blocker_id = $2 AND target_id = $1))`, left, right).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return ErrBlocked
	}
	return nil
}

func IsFriend(ctx context.Context, db rowQuery, left, right string) (bool, error) {
	var exists bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM friendships WHERE first_id = $1 AND second_id = $2)`,
		min(left, right), max(left, right)).Scan(&exists)
	return exists, err
}

// Request returns the new request ID. An existing identical relationship
// returns an empty ID so the caller can avoid a duplicate notification.
func Request(ctx context.Context, tx *sql.Tx, sender, target string) (string, error) {
	if err := RequireUnblocked(ctx, tx, sender, target); err != nil {
		return "", err
	}
	friend, err := IsFriend(ctx, tx, sender, target)
	if err != nil || friend {
		return "", err
	}
	var from string
	err = tx.QueryRowContext(ctx, `SELECT sender_id FROM friend_requests WHERE (sender_id = $1 AND target_id = $2)
		OR (sender_id = $2 AND target_id = $1) LIMIT 1`, sender, target).Scan(&from)
	if err == nil {
		if from != sender {
			return "", ErrConflict
		}
		return "", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM friend_requests WHERE sender_id = $1`, sender).Scan(&pending); err != nil {
		return "", err
	}
	if pending >= 50 {
		return "", ErrConflict
	}
	id := rand.Text()
	_, err = tx.ExecContext(ctx, `INSERT INTO friend_requests (id, sender_id, target_id) VALUES ($1, $2, $3)`, id, sender, target)
	return id, err
}

// Accept returns the invitation ID for a newly accepted friendship.
func Accept(ctx context.Context, tx *sql.Tx, sender, recipient string) (string, error) {
	if err := RequireUnblocked(ctx, tx, sender, recipient); err != nil {
		return "", err
	}
	friend, err := IsFriend(ctx, tx, sender, recipient)
	if err != nil || friend {
		return "", err
	}
	var requestID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM friend_requests WHERE sender_id = $1 AND target_id = $2`, sender, recipient).Scan(&requestID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	for _, account := range []string{sender, recipient} {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM friendships WHERE first_id = $1 OR second_id = $1`, account).Scan(&count); err != nil {
			return "", err
		}
		if count >= 250 {
			return "", ErrConflict
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO friendships (first_id, second_id) VALUES ($1, $2)`,
		min(sender, recipient), max(sender, recipient)); err != nil {
		return "", err
	}
	return requestID, removeRequests(ctx, tx, sender, recipient)
}

// Remove clears requests and optionally the active friendship. The result
// indicates whether the caller needs to publish a friendship change.
func Remove(ctx context.Context, tx *sql.Tx, left, right string, pendingOnly bool) (bool, error) {
	var removed bool
	if !pendingOnly {
		result, err := tx.ExecContext(ctx, `DELETE FROM friendships WHERE first_id = $1 AND second_id = $2`, min(left, right), max(left, right))
		if err != nil {
			return false, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		removed = count != 0
	}
	return removed, removeRequests(ctx, tx, left, right)
}

// Block removes the relationship and requests in the same transaction as the block.
func Block(ctx context.Context, tx *sql.Tx, account, target string) (bool, error) {
	var blocks int
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(bool_or(target_id = $2), FALSE)
		FROM account_blocks WHERE blocker_id = $1`, account, target).Scan(&blocks, &exists); err != nil {
		return false, err
	}
	if blocks >= 250 && !exists {
		return false, ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO account_blocks (blocker_id, target_id) VALUES ($1, $2)
		ON CONFLICT (blocker_id, target_id) DO NOTHING`, account, target); err != nil {
		return false, err
	}
	return Remove(ctx, tx, account, target, false)
}

func Unblock(ctx context.Context, db *sql.DB, account, target string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM account_blocks WHERE blocker_id = $1 AND target_id = $2`, account, target)
	return err
}

func removeRequests(ctx context.Context, tx *sql.Tx, left, right string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM friend_requests WHERE (sender_id = $1 AND target_id = $2)
		OR (sender_id = $2 AND target_id = $1)`, left, right)
	return err
}

// RetireAccountTx removes all relationships of a locked account being purged.
func RetireAccountTx(ctx context.Context, tx *sql.Tx, account string) error {
	for _, query := range []string{
		`DELETE FROM friend_requests WHERE sender_id = $1 OR target_id = $1`,
		`DELETE FROM friendships WHERE first_id = $1 OR second_id = $1`,
		`DELETE FROM account_blocks WHERE blocker_id = $1 OR target_id = $1`,
	} {
		if _, err := tx.ExecContext(ctx, query, account); err != nil {
			return err
		}
	}
	return nil
}
