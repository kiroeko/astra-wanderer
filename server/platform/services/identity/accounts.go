package identity

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

var ErrInvalidAccount = errors.New("invalid account")
var ErrUsernameTaken = fmt.Errorf("username already in use: %w", postgres.ErrConflict)

type accountWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type PasswordRegistration struct {
	Username    string `json:"username"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

// CreatePasswordAccount creates a username login in the supplied database or transaction.
func CreatePasswordAccount(ctx context.Context, writer accountWriter, passwords *credentials.Passwords,
	input PasswordRegistration, role Role) (Account, error) {
	username, validUsername := NormalizeUsername(input.Username)
	email, validEmail := NormalizeOptionalEmail(input.Email)
	displayName := strings.TrimSpace(input.DisplayName)
	if !validUsername || !validEmail || !keys.ValidDisplayName(displayName) || !credentials.ValidPassword(input.Password) {
		return Account{}, ErrInvalidAccount
	}
	switch role {
	case Player, Moderator, Operator, Admin:
	default:
		return Account{}, ErrInvalidAccount
	}
	record, err := passwords.Record(ctx, input.Password)
	if err != nil {
		return Account{}, err
	}
	account := Account{ID: rand.Text(), Username: username, Email: email, DisplayName: displayName, Role: role}
	return account, InsertAccount(ctx, writer, account, record, "", false)
}

// LockAccountForUpdate takes an exclusive row lock on an account that is not
// pending deletion. The lock is held until the caller's transaction ends.
func LockAccountForUpdate(ctx context.Context, tx *sql.Tx, account string) error {
	var found string
	return tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL
		FOR UPDATE`, account).Scan(&found)
}

// LockAccountPendingDeletionForUpdate locks the row that a purge is completing.
func LockAccountPendingDeletionForUpdate(ctx context.Context, tx *sql.Tx, account string) error {
	var found string
	return tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NOT NULL
		FOR UPDATE`, account).Scan(&found)
}

// LockAccounts locks active accounts in the supplied canonical ID order.
// A no-key lock keeps foreign-key writes, such as inbox delivery, compatible.
func LockAccounts(ctx context.Context, tx *sql.Tx, orderedIDs ...string) error {
	for _, id := range orderedIDs {
		var found string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL
			FOR NO KEY UPDATE`, id).Scan(&found); err != nil {
			return err
		}
	}
	return nil
}

// SetDisplayNameTx updates an active account name and its revision together.
// A byte-for-byte unchanged name returns an empty revision.
func SetDisplayNameTx(ctx context.Context, tx *sql.Tx, account, name string) (string, error) {
	if !keys.Valid(account, 64) || !keys.ValidDisplayName(name) {
		return "", postgres.ErrInvalid
	}
	var revision string
	err := tx.QueryRowContext(ctx, `UPDATE accounts SET display_name = $2, profile_revision = profile_revision + 1
		WHERE id = $1 AND deletion_requested_at IS NULL AND display_name COLLATE "C" IS DISTINCT FROM $2
		RETURNING profile_revision::text`, account, name).Scan(&revision)
	if postgres.IsMissing(err) {
		return "", nil
	}
	return revision, err
}

// RequireActiveTx checks accounts whose lifetime the caller has fenced in
// this transaction. Durable payouts can use a different retirement policy.
func RequireActiveTx(ctx context.Context, tx *sql.Tx, accounts []string) error {
	if len(accounts) == 0 {
		return nil
	}
	var pending bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts
		WHERE id = ANY($1::varchar[]) AND deletion_requested_at IS NOT NULL)`, accounts).Scan(&pending)
	if err == nil && pending {
		return postgres.ErrNotFound
	}
	return err
}

// InsertAccount writes an account with its previously derived password record.
func InsertAccount(ctx context.Context, writer accountWriter, account Account, password []byte, template string, mfaRequired bool) error {
	_, err := writer.ExecContext(ctx, `INSERT INTO accounts
		(id, email, username, display_name, password_hash, role, operator_acl_key, operator_mfa_required)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8)`,
		account.ID, account.Email, account.Username, account.DisplayName, password, account.Role, template, mfaRequired)
	var conflict *pgconn.PgError
	if errors.As(err, &conflict) && conflict.Code == "23505" && conflict.ConstraintName == "accounts_login_username" {
		return ErrUsernameTaken
	}
	return err
}
