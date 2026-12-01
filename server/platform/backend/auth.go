package backend

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/gameaccess"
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

// CreateAccount creates a password account. The public registration route
// always supplies Player for the role.
func (s *Store) CreateAccount(ctx context.Context, input identity.PasswordRegistration, role Role) (Account, error) {
	account, err := identity.CreatePasswordAccount(ctx, s.db, s.passwords, input, role)
	if errors.Is(err, identity.ErrInvalidAccount) {
		return Account{}, ErrInvalid
	}
	return account, DuplicateRecord(err)
}

func (s *Store) Login(ctx context.Context, username, password string) (Session, error) {
	return s.login(ctx, username, password, "game")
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
	if user.Scope != "game" {
		return identity.Logout(ctx, s.db, user)
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (int64, error) {
		if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
			return 0, err
		}
		return gameaccess.RevokeGameSessionTx(ctx, tx, user.ID, user.SessionID)
	})
	return err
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
