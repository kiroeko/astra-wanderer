// Package storage owns collection objects, object policies, revisions and indexes.
package storage

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

const maxValueBytes = 16 << 10

var (
	ErrInvalid   = postgres.ErrInvalid
	ErrNotFound  = postgres.ErrNotFound
	ErrConflict  = postgres.ErrConflict
	ErrForbidden = identity.ErrForbidden
	ErrQuota     = postgres.ErrLimit
)

type Repository struct{ db *sql.DB }

func New(db *sql.DB) Repository { return Repository{db: db} }

type rowScanner interface{ Scan(...any) error }

func lockAccounts(ctx context.Context, tx *sql.Tx, owners ...string) error {
	err := identity.LockAccounts(ctx, tx, owners...)
	if postgres.IsMissing(err) {
		return ErrNotFound
	}
	return err
}
