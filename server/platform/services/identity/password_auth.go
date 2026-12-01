package identity

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

func LoginGamePassword(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, username, password string) (Session, error) {
	return WithVerifiedGamePassword(ctx, db, passwords, username, password,
		func(tx *sql.Tx, user Identity) (Session, error) { return IssueSession(ctx, tx, user, "") })
}

// WithVerifiedGamePassword serializes game sign-in policy with the verified
// credential, account access changes and session rotation.
func WithVerifiedGamePassword(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, username, password string,
	issue func(*sql.Tx, Identity) (Session, error)) (Session, error) {
	account, record, err := verifyPassword(ctx, db, passwords, username, password)
	if err != nil {
		return Session{}, err
	}
	// Lock the account before inserting a session. A reset or role change
	// that won the lock invalidates the credential checked before this transaction.
	return transact(ctx, db, func(tx *sql.Tx) (Session, error) {
		var current string
		err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1
			AND password_hash = $2 AND role = $3 AND deletion_requested_at IS NULL
			AND (banned_until IS NULL OR banned_until <= statement_timestamp())
			FOR UPDATE`, account.ID, record, account.Role).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return Session{}, ErrUnauthorized
		}
		if err != nil {
			return Session{}, err
		}
		return issue(tx, Identity{Account: account, SessionID: rand.Text(), Scope: "game"})
	})
}

func verifyPassword(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, username, password string) (Account, []byte, error) {
	username, ok := NormalizeUsername(username)
	if !ok || !credentials.ValidPassword(password) {
		return Account{}, nil, ErrUnauthorized
	}
	account, record, allowed, err := readPasswordCredential(ctx, db, username)
	if err != nil {
		return Account{}, nil, err
	}
	matches, err := passwords.Matches(ctx, password, record)
	if err != nil {
		return Account{}, nil, err
	}
	if !matches || !allowed {
		return Account{}, nil, ErrUnauthorized
	}
	return account, record, nil
}

func readPasswordCredential(ctx context.Context, db *sql.DB, username string) (Account, []byte, bool, error) {
	var account Account
	var record []byte
	var allowed bool
	err := db.QueryRowContext(ctx, `SELECT id, email, username, display_name, role, password_hash,
		(deletion_requested_at IS NULL AND (banned_until IS NULL OR banned_until <= statement_timestamp()))
		FROM accounts WHERE username = $1 AND username <> ''`, username).Scan(
		&account.ID, &account.Email, &account.Username, &account.DisplayName, &account.Role, &record, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		// Unknown credentials cost the same password derivation as known ones.
		record = make([]byte, credentials.RecordSize)
		err = nil
	} else if err != nil {
		return Account{}, nil, false, err
	}
	return account, record, allowed, err
}
