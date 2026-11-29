// Package guilds owns guild profiles, members, applications, invitations and bans.
package guilds

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var (
	ErrInvalid   = errors.New("invalid request")
	ErrNotFound  = errors.New("record not found")
	ErrConflict  = errors.New("record already exists or has changed")
	ErrForbidden = errors.New("permission denied")
)

// Effects stage cross-domain writes in the same transaction as a guild change.
// Invite authorization may also use the caller's installed social policy.
type Effects struct {
	AuthorizeInvite      func(ctx context.Context, tx *sql.Tx, from, to string) error
	Notify               func(ctx context.Context, tx *sql.Tx, account, key, kind string, data any) error
	InvalidateMembership func(ctx context.Context, tx *sql.Tx, guild string) error
}

type Repository struct {
	db      *sql.DB
	effects Effects
}

func New(db *sql.DB, effects Effects) Repository {
	return Repository{db: db, effects: effects}
}

func (s Repository) notify(ctx context.Context, tx *sql.Tx, account, key, kind string, data any) error {
	if s.effects.Notify == nil {
		return nil
	}
	return s.effects.Notify(ctx, tx, account, key, kind, data)
}

func (s Repository) invalidateMembership(ctx context.Context, tx *sql.Tx, guild string) error {
	if s.effects.InvalidateMembership == nil {
		return nil
	}
	return s.effects.InvalidateMembership(ctx, tx, guild)
}

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type rowScanner interface{ Scan(...any) error }

func validName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= 32 &&
		!strings.ContainsAny(name, "\x00\r\n\t")
}

func isMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func sqlState(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return ""
}

func duplicateRecord(err error) error {
	if sqlState(err) == "23505" {
		return ErrConflict
	}
	return err
}

func parseCursor(scope, cursor string) (string, error) {
	id, ok := keys.DecodeCursor(scope, cursor, 64)
	if !ok {
		return "", ErrInvalid
	}
	return id, nil
}

func lockAccounts(ctx context.Context, tx *sql.Tx, orderedIDs ...string) error {
	err := identity.LockAccounts(ctx, tx, orderedIDs...)
	if isMissing(err) {
		return ErrNotFound
	}
	return err
}

func inTx[T any](ctx context.Context, repo Repository, work func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := repo.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	result, err := work(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return result, nil
}
