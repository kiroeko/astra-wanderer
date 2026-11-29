package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/mail"
	"strings"
	"unicode/utf8"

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

func normalizeEmail(email string) (string, bool) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || len(email) > 254 {
		return "", false
	}
	for _, value := range email {
		if value > 127 {
			return "", false
		}
	}
	address, err := mail.ParseAddress(email)
	return email, err == nil && address.Address == email && address.Name == ""
}

func normalizeOptionalEmail(email string) (string, bool) {
	if strings.TrimSpace(email) == "" {
		return "", true
	}
	return normalizeEmail(email)
}

func normalizeUsername(username string) (string, bool) {
	username = strings.TrimSpace(username)
	if len(username) < 3 || !ValidKey(username, 32) {
		return "", false
	}
	return strings.ToLower(username), true
}

func validName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= 32 &&
		!strings.ContainsAny(name, "\x00\r\n\t")
}

func validPassword(password string) bool { return credentials.ValidPassword(password) }

// CreateAccount creates an email-based account. The public registration route
// always supplies Player for the role.
func (s *Store) CreateAccount(ctx context.Context, email, displayName, password string, role Role) (Account, error) {
	email, ok := normalizeEmail(email)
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
	account, record, err := s.verifyPassword(ctx, identifier, password)
	if err != nil {
		return Session{}, err
	}
	// Lock the account before inserting a session. A reset or role change
	// that won the lock invalidates the credential checked before this transaction.
	return InTx(ctx, s, func(tx *sql.Tx) (Session, error) {
		var current string
		err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1
			AND password_hash = $2 AND role = $3 AND (banned_until IS NULL OR banned_until <= statement_timestamp())
			FOR UPDATE`, account.ID, record, account.Role).Scan(&current)
		if IsMissing(err) {
			return Session{}, ErrUnauthorized
		}
		if err != nil {
			return Session{}, err
		}
		return issueSession(ctx, tx, Identity{Account: account, SessionID: rand.Text(), Scope: scope}, "")
	})
}

func (s *Store) verifyPassword(ctx context.Context, email, password string) (Account, []byte, error) {
	email, ok := normalizeEmail(email)
	if !ok || !validPassword(password) {
		return Account{}, nil, ErrUnauthorized
	}
	account, record, allowed, err := s.readPasswordCredential(ctx, email, false)
	if err != nil {
		return Account{}, nil, err
	}
	matches, err := s.passwords.Matches(ctx, password, record)
	if err != nil {
		return Account{}, nil, err
	}
	if !matches || !allowed {
		return Account{}, nil, ErrUnauthorized
	}
	return account, record, nil
}

func (s *Store) readPasswordCredential(ctx context.Context, identifier string, byUsername bool) (Account, []byte, bool, error) {
	var account Account
	var record []byte
	var allowed bool
	predicate := `email = $1 AND email <> ''`
	if byUsername {
		predicate = `username = $1 AND username <> ''`
	}
	err := s.db.QueryRowContext(ctx, `SELECT id, email, username, display_name, role, password_hash,
		(banned_until IS NULL OR banned_until <= statement_timestamp()) FROM accounts WHERE `+predicate, identifier).Scan(
		&account.ID, &account.Email, &account.Username, &account.DisplayName, &account.Role, &record, &allowed)
	if IsMissing(err) {
		// Unknown credentials cost the same password derivation as known ones.
		record = make([]byte, credentials.RecordSize)
		err = nil
	} else if err != nil {
		return Account{}, nil, false, err
	}
	return account, record, allowed, err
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
