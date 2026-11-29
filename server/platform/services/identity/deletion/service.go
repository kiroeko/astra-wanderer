// Package deletion owns the durable account-deletion request and completion.
package deletion

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

type Status struct {
	State       string     `json:"state"`
	RequestedAt time.Time  `json:"requested_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// Effects are selected by the program that installs the database components.
// Quiesce releases live resources before the worker opens the cleanup
// transaction. LockDependencies acquires locks that must precede the account.
// Purge removes or anonymizes dependent records under the account lock.
type Effects struct {
	Revoke           func(context.Context, *sql.Tx, string) error
	Quiesce          func(context.Context, string) error
	LockDependencies func(context.Context, *sql.Tx, string) error
	Purge            func(context.Context, *sql.Tx, string) error
}

type Service struct {
	db        *sql.DB
	passwords *credentials.Passwords
	effects   Effects
}

var (
	ErrPending  = errors.New("account deletion is waiting for active room or match work")
	ErrNotFound = postgres.ErrNotFound
)

func New(db *sql.DB, passwords *credentials.Passwords, effects Effects) *Service {
	return &Service{db: db, passwords: passwords, effects: effects}
}

func (s *Service) VerifyProof(ctx context.Context, user identity.Identity, access [32]byte, input identity.AccountProofInput) (identity.AccountProof, error) {
	return identity.VerifyAccountProof(ctx, s.db, s.passwords, user, access, input)
}

func (s *Service) Request(ctx context.Context, proof identity.AccountProof, receipt [32]byte) (Status, error) {
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (Status, error) {
		if err := proof.CheckTx(ctx, tx, true); err != nil {
			return Status{}, err
		}
		return s.EnqueueTx(ctx, tx, proof.AccountID(), receipt)
	})
}

// EnqueueTx requires authorization and an account lock from the caller.
func (s *Service) EnqueueTx(ctx context.Context, tx *sql.Tx, account string, receipt [32]byte) (Status, error) {
	status := Status{State: "pending"}
	if err := tx.QueryRowContext(ctx, `INSERT INTO account_deletions (account_id, request_hash) VALUES ($1, $2)
		RETURNING requested_at`, account, receipt[:]).Scan(&status.RequestedAt); err != nil {
		return Status{}, postgres.DuplicateRecord(err)
	}
	// Clearing the credential also fences a password login already in progress.
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET deletion_requested_at = $2, email = '', username = '',
		password_hash = ''::bytea, guest_key_hash = NULL, display_name = '已注销玩家' WHERE id = $1`, account, status.RequestedAt); err != nil {
		return Status{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp()
		WHERE account_id = $1 AND revoked_at IS NULL`, account); err != nil {
		return Status{}, err
	}
	if s.effects.Revoke != nil {
		if err := s.effects.Revoke(ctx, tx, account); err != nil {
			return Status{}, err
		}
	}
	return status, nil
}

const visibleDeletion = `SELECT requested_at, completed_at FROM account_deletions
	WHERE (completed_at IS NULL OR completed_at > statement_timestamp() - INTERVAL '30 days')`

func (s *Service) ByReceipt(ctx context.Context, receipt [32]byte) (Status, error) {
	return scanStatus(s.db.QueryRowContext(ctx, visibleDeletion+` AND request_hash = $1`, receipt[:]))
}

func ByAccount(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, account string) (Status, error) {
	return scanStatus(db.QueryRowContext(ctx, visibleDeletion+` AND account_id = $1`, account))
}

func scanStatus(row *sql.Row) (Status, error) {
	status := Status{State: "pending"}
	err := row.Scan(&status.RequestedAt, &status.CompletedAt)
	if postgres.IsMissing(err) {
		return Status{}, ErrNotFound
	}
	if status.CompletedAt != nil {
		status.State = "complete"
	}
	return status, err
}
