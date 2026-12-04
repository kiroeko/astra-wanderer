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
	PurgeAfter  time.Time  `json:"purge_after"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	CancelledAt *time.Time `json:"cancelled_at,omitempty"`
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
		return s.enqueueTx(ctx, tx, proof.AccountID(), receipt, true)
	})
}

// EnqueueTx requires authorization and an account lock from the caller.
func (s *Service) EnqueueTx(ctx context.Context, tx *sql.Tx, account string, receipt [32]byte) (Status, error) {
	return s.enqueueTx(ctx, tx, account, receipt, false)
}

func (s *Service) enqueueTx(ctx context.Context, tx *sql.Tx, account string, receipt [32]byte, selfService bool) (Status, error) {
	status, err := scanStatus(tx.QueryRowContext(ctx, `WITH deadline AS (
		SELECT CASE WHEN $3 THEN statement_timestamp() + INTERVAL '720 hours' END AS cancel_until
	)
	INSERT INTO account_deletions (account_id, request_hash, purge_after, cancel_until)
	SELECT $1, $2, COALESCE(cancel_until, statement_timestamp()), cancel_until FROM deadline
	RETURNING `+statusColumns, account, receipt[:], selfService))
	if err != nil {
		return Status{}, postgres.DuplicateRecord(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET deletion_requested_at = $2 WHERE id = $1`, account, status.RequestedAt); err != nil {
		return Status{}, err
	}
	if s.effects.Revoke != nil {
		if err := s.effects.Revoke(ctx, tx, account); err != nil {
			return Status{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp(), room_access_revoked = TRUE
		WHERE account_id = $1 AND revoked_at IS NULL`, account); err != nil {
		return Status{}, err
	}
	return status, nil
}

// ExpediteTx makes deletion irreversible under the caller's authorized
// account lock. The operator receipt has no player or account identifier.
func (s *Service) ExpediteTx(ctx context.Context, tx *sql.Tx, account, receipt string, digest [32]byte) (string, error) {
	expedite := func() (string, error) {
		var operatorReceipt string
		err := tx.QueryRowContext(ctx, `UPDATE account_deletions SET
			purge_after = LEAST(purge_after, statement_timestamp()),
			retry_at = LEAST(retry_at, statement_timestamp()),
			cancel_until = NULL, operator_receipt = COALESCE(operator_receipt, $2)
			WHERE account_id = $1 RETURNING operator_receipt`, account, receipt).Scan(&operatorReceipt)
		return operatorReceipt, err
	}
	operatorReceipt, err := expedite()
	if !postgres.IsMissing(err) {
		return operatorReceipt, err
	}
	if _, err := s.EnqueueTx(ctx, tx, account, digest); err != nil {
		return "", err
	}
	return expedite()
}

const statusColumns = `requested_at, purge_after, completed_at, cancelled_at,
	COALESCE(cancel_until > clock_timestamp(), FALSE)`

const visibleDeletion = `SELECT ` + statusColumns + ` FROM account_deletions
	WHERE (account_id IS NOT NULL OR COALESCE(completed_at, cancelled_at) > statement_timestamp() - INTERVAL '720 hours')`

func (s *Service) ByReceipt(ctx context.Context, receipt [32]byte) (Status, error) {
	return scanStatus(s.db.QueryRowContext(ctx, visibleDeletion+` AND request_hash = $1`, receipt[:]))
}

func ByOperatorReceipt(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, receipt string) (Status, error) {
	return scanStatus(db.QueryRowContext(ctx, visibleDeletion+` AND operator_receipt = $1`, receipt))
}

func ByAccount(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, account string) (Status, error) {
	return scanStatus(db.QueryRowContext(ctx, visibleDeletion+` AND account_id = $1`, account))
}

func scanStatus(row *sql.Row) (Status, error) {
	status := Status{State: "pending"}
	var cooling bool
	err := row.Scan(&status.RequestedAt, &status.PurgeAfter, &status.CompletedAt, &status.CancelledAt, &cooling)
	if postgres.IsMissing(err) {
		return Status{}, ErrNotFound
	}
	if status.CompletedAt != nil {
		status.State = "complete"
	} else if status.CancelledAt != nil {
		status.State = "cancelled"
	} else if cooling {
		status.State = "cooldown"
	}
	return status, err
}
