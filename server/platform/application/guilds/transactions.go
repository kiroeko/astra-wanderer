// Package guilds coordinates guild commands that include authorization and audit.
package guilds

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const (
	WritePermission  = "guilds.write"
	DeletePermission = "guilds.delete"
)

type UseCases struct{ db *sql.DB }

func New(db *sql.DB) (*UseCases, error) {
	if db == nil {
		return nil, errors.New("guild commands require a database")
	}
	return &UseCases{db: db}, nil
}

func (s *UseCases) ReadOperator(ctx context.Context, guild string) (domain.OperatorGuild, error) {
	return domain.ReadOperator(ctx, s.db, guild)
}

type RevisionCommand struct {
	Revision string `json:"revision"`
	Reason   string `json:"reason"`
}

// RecordRevisionChange guards the supplied revision and writes the receipt
// and audit in the same transaction as the domain change.
func RecordRevisionChange[T any](ctx context.Context, s *UseCases, actor identity.Identity, permission, action, guild, request string,
	command RevisionCommand, input any, affectedAccounts []string, apply func(*sql.Tx, string, domain.LockedState) (T, error)) (T, error) {
	var empty T
	revision, err := strconv.ParseInt(command.Revision, 10, 64)
	if !keys.Valid(guild, 64) || err != nil || revision < 1 || strconv.FormatInt(revision, 10) != command.Revision {
		return empty, domain.ErrInvalid
	}
	audit := struct {
		Revision string `json:"revision"`
		Fields   any    `json:"fields,omitempty"`
	}{command.Revision, input}
	locked := domain.OrderedAccounts(actor.ID, affectedAccounts)
	return staff.RecordChange(ctx, s.db, actor, permission, request, action, guild, command.Reason, audit, func(tx *sql.Tx) (T, error) {
		if err := lockUnbannedAccounts(ctx, tx, locked); err != nil {
			return empty, err
		}
		if err := staff.RequireTx(ctx, tx, actor, permission); err != nil {
			return empty, err
		}
		state, err := domain.LockStateTx(ctx, tx, guild, revision)
		if err != nil {
			return empty, err
		}
		return apply(tx, guild, state)
	})
}

func RecordApplicationChange[T any](ctx context.Context, s *UseCases, actor identity.Identity, action, guild, request, reason string,
	input any, write func(*sql.Tx) (T, error)) (T, error) {
	return staff.RecordChange(ctx, s.db, actor, WritePermission, request, action, guild, reason, input, write)
}

// LockApplicationChange matches the lock order for player joins. A rejected
// application's account may be banned at decision time.
func LockApplicationChange(ctx context.Context, tx *sql.Tx, actor identity.Identity, guild string, applicants []string, admit bool) error {
	accounts := domain.OrderedAccounts(actor.ID, applicants)
	var err error
	if admit {
		err = lockUnbannedAccounts(ctx, tx, accounts)
	} else {
		err = lockAccounts(ctx, tx, accounts)
	}
	if err != nil {
		return err
	}
	if err := staff.RequireTx(ctx, tx, actor, WritePermission); err != nil {
		return err
	}
	_, err = domain.LockTx(ctx, tx, guild)
	return err
}

func (s *UseCases) ChangeBan(ctx context.Context, actor identity.Identity, guild, request, action, reason string, accounts []string, audit any,
	mutation func(*sql.Tx, string) error) error {
	ids := slices.Concat(accounts, []string{actor.ID})
	slices.Sort(ids)
	ids = slices.Compact(ids)
	change := func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, ids); err != nil {
			return struct{}{}, err
		}
		if actor.Scope == "operator" {
			if err := staff.RequireTx(ctx, tx, actor, WritePermission); err != nil {
				return struct{}{}, err
			}
		}
		if _, err := domain.LockTx(ctx, tx, guild); err != nil {
			return struct{}{}, err
		}
		issuer, err := domain.BanIssuer(ctx, tx, guild, actor.ID, actor.Scope == "operator")
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, mutation(tx, issuer)
	}
	if actor.Scope == "operator" {
		_, err := staff.RecordChange(ctx, s.db, actor, WritePermission, request, action, guild, reason, audit, change)
		return err
	}
	_, err := postgres.InTx(ctx, s.db, change)
	return err
}

func lockAccounts(ctx context.Context, tx *sql.Tx, accounts []string) error {
	err := identity.LockAccounts(ctx, tx, accounts...)
	if postgres.IsMissing(err) {
		return domain.ErrNotFound
	}
	return err
}

func lockUnbannedAccounts(ctx context.Context, tx *sql.Tx, accounts []string) error {
	rows, err := tx.QueryContext(ctx, `SELECT (banned_until IS NULL OR banned_until <= statement_timestamp())
		FROM accounts WHERE id = ANY($1::varchar[]) ORDER BY id FOR NO KEY UPDATE`, accounts)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var allowed bool
		if err := rows.Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return identity.ErrForbidden
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(accounts) {
		return domain.ErrNotFound
	}
	return nil
}
