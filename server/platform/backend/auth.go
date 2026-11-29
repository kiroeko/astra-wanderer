package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

const (
	Player    = identity.Player
	Moderator = identity.Moderator
	Operator  = identity.Operator
	Admin     = identity.Admin
)

type Role = identity.Role
type Account = identity.Account
type Identity = identity.Identity
type Session = identity.Session

func validName(name string) bool { return keys.ValidDisplayName(name) }

func validPassword(password string) bool { return credentials.ValidPassword(password) }

// CreateAccount creates an email-based account. The public registration route
// always supplies Player for the role.
func (s *Store) CreateAccount(ctx context.Context, email, displayName, password string, role Role) (Account, error) {
	email, ok := identity.NormalizeEmail(email)
	displayName = strings.TrimSpace(displayName)
	if !ok || !validName(displayName) || !validPassword(password) {
		return Account{}, ErrInvalid
	}
	switch role {
	case Player, Moderator, Operator, Admin:
	default:
		return Account{}, ErrInvalid
	}
	record, err := s.passwords.Record(ctx, password)
	if err != nil {
		return Account{}, err
	}
	account := Account{ID: rand.Text(), Email: email, DisplayName: displayName, Role: role}
	return account, insertAccount(ctx, s.db, account, record, "", false)
}

func insertAccount(ctx context.Context, writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, account Account, password []byte, template string, mfaRequired bool) error {
	_, err := writer.ExecContext(ctx, `INSERT INTO accounts
		(id, email, username, display_name, password_hash, role, operator_acl_key, operator_mfa_required)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8)`,
		account.ID, account.Email, account.Username, account.DisplayName, password, account.Role, template, mfaRequired)
	return DuplicateRecord(err)
}

func (s *Store) Login(ctx context.Context, email, password string) (Session, error) {
	return s.login(ctx, email, password, "game")
}

func (s *Store) login(ctx context.Context, identifier, password, scope string) (Session, error) {
	if scope == "operator" {
		return s.loginOperator(ctx, nil, identifier, password, "")
	}
	return identity.LoginGamePassword(ctx, s.db, s.passwords, identifier, password)
}

func (s *Store) Authenticate(ctx context.Context, accessToken string) (Identity, error) {
	return identity.Authenticate(ctx, s.db, accessToken)
}

func (s *Store) Refresh(ctx context.Context, refreshToken string) (Session, error) {
	return identity.Refresh(ctx, s.db, refreshToken)
}

func (s *Store) Logout(ctx context.Context, user Identity) error {
	return identity.Logout(ctx, s.db, user)
}

func lockGameSession(ctx context.Context, tx *sql.Tx, user Identity) error {
	return identity.LockGameSession(ctx, tx, user)
}

func lockAccessSession(ctx context.Context, tx *sql.Tx, user Identity, hash [32]byte) error {
	return identity.LockAccessSession(ctx, tx, user, hash)
}

func issueSession(ctx context.Context, tx *sql.Tx, user Identity, platform string) (Session, error) {
	return identity.IssueSession(ctx, tx, user, platform)
}

func tokenHash(token string) ([32]byte, bool) { return credentials.TokenHash(token) }
