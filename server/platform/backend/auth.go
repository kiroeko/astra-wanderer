package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	accessLifetime  = 30 * time.Minute
	refreshLifetime = 30 * 24 * time.Hour
	passwordFormat  = 1
	passwordSalt    = 16
	passwordDigest  = 32
)

type Role string

const (
	Player    Role = "player"
	Moderator Role = "moderator"
	Operator  Role = "operator"
	Admin     Role = "admin"
)

type Account struct {
	ID              string `json:"id"`
	Email           string `json:"email"`
	Username        string `json:"username,omitempty"`
	DisplayName     string `json:"display_name"`
	Role            Role   `json:"role"`
	Guest           bool   `json:"guest,omitempty"`
	ProfileRevision string `json:"profile_revision,omitempty"`
}

type Identity struct {
	Account
	SessionID string `json:"session_id"`
	Scope     string `json:"scope"`
}

type Session struct {
	Identity
	AccessToken    string    `json:"access_token"`
	RefreshToken   string    `json:"refresh_token"`
	AccessExpires  time.Time `json:"access_expires"`
	RefreshExpires time.Time `json:"refresh_expires"`
}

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

func validPassword(password string) bool { return len(password) >= 12 && len(password) <= 256 }

func (s *Store) derivePassword(ctx context.Context, password string, salt []byte) ([]byte, error) {
	select {
	case s.passwordSlots <- struct{}{}:
		defer func() { <-s.passwordSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, passwordDigest), nil
}

func (s *Store) passwordRecord(ctx context.Context, password string) ([]byte, error) {
	record := make([]byte, 1+passwordSalt, 1+passwordSalt+passwordDigest)
	record[0] = passwordFormat
	rand.Read(record[1:])
	digest, err := s.derivePassword(ctx, password, record[1:])
	if err != nil {
		return nil, err
	}
	return append(record, digest...), nil
}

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
	record, err := s.passwordRecord(ctx, password)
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
	matches, err := s.passwordMatches(ctx, password, record)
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
		record = make([]byte, 1+passwordSalt+passwordDigest)
		err = nil
	} else if err != nil {
		return Account{}, nil, false, err
	}
	return account, record, allowed, err
}

func (s *Store) passwordMatches(ctx context.Context, password string, record []byte) (bool, error) {
	if len(record) != 1+passwordSalt+passwordDigest {
		return false, nil
	}
	digest, err := s.derivePassword(ctx, password, record[1:1+passwordSalt])
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(digest, record[1+passwordSalt:]) == 1 && record[0] == passwordFormat, nil
}

func (s *Store) Authenticate(ctx context.Context, accessToken string) (Identity, error) {
	hash, ok := tokenHash(accessToken)
	if !ok {
		return Identity{}, ErrUnauthorized
	}
	var user Identity
	err := s.db.QueryRowContext(ctx, `SELECT a.id, a.email, a.username, a.display_name, a.role, a.guest, a.profile_revision::text, s.id, s.scope
		FROM auth_sessions s JOIN accounts a ON a.id = s.account_id
		WHERE s.access_hash = $1 AND s.revoked_at IS NULL AND s.access_expires > statement_timestamp()
		AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`, hash[:]).Scan(
		&user.ID, &user.Email, &user.Username, &user.DisplayName, &user.Role, &user.Guest, &user.ProfileRevision, &user.SessionID, &user.Scope)
	if IsMissing(err) {
		return Identity{}, ErrUnauthorized
	}
	return user, err
}

const validRefreshSession = ` FROM auth_sessions s JOIN accounts a ON a.id = s.account_id
	WHERE s.refresh_hash = $1 AND s.revoked_at IS NULL AND s.refresh_expires > statement_timestamp()
	AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`

func (s *Store) Refresh(ctx context.Context, refreshToken string) (Session, error) {
	hash, ok := tokenHash(refreshToken)
	if !ok {
		return Session{}, ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, err
	}
	defer tx.Rollback()
	var user Identity
	err = tx.QueryRowContext(ctx, `SELECT a.id, a.email, a.username, a.display_name, a.role, a.guest, s.id, s.scope`+
		validRefreshSession+` FOR UPDATE OF a`, hash[:]).Scan(
		&user.ID, &user.Email, &user.Username, &user.DisplayName, &user.Role, &user.Guest, &user.SessionID, &user.Scope)
	if IsMissing(err) {
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, err
	}
	if user.Scope == "operator" && roleLevel(user.Role) < roleLevel(Moderator) {
		return Session{}, ErrUnauthorized
	}
	session, access, refresh := newSession(user)
	// The account lock serializes this update with password resets and platform
	// unlink. Recheck the token because the original SELECT can predate a competing refresh.
	err = tx.QueryRowContext(ctx, `UPDATE auth_sessions SET access_hash = $1, refresh_hash = $2,
		access_expires = statement_timestamp() + $3 * INTERVAL '1 second',
		refresh_expires = statement_timestamp() + $4 * INTERVAL '1 second'
		WHERE id = $5 AND refresh_hash = $6 AND revoked_at IS NULL AND refresh_expires > statement_timestamp()
		RETURNING access_expires, refresh_expires`, access[:], refresh[:], int64(accessLifetime/time.Second),
		int64(refreshLifetime/time.Second), user.SessionID, hash[:]).Scan(&session.AccessExpires, &session.RefreshExpires)
	if IsMissing(err) {
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, err
	}
	if err := tx.Commit(); err != nil {
		return Session{}, err
	}
	return session, nil
}

func (s *Store) Logout(ctx context.Context, user Identity) error {
	_, err := s.db.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp()
		WHERE account_id = $1 AND id = $2 AND revoked_at IS NULL`, user.ID, user.SessionID)
	return err
}

// Lock the session after the account so sensitive changes serialize with
// refresh and do not accept a session that has already logged out.
func lockGameSession(ctx context.Context, tx *sql.Tx, user Identity) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2 AND scope = 'game'
		AND revoked_at IS NULL AND access_expires > statement_timestamp() FOR UPDATE`, user.SessionID, user.ID).Scan(&id)
	if IsMissing(err) {
		return ErrUnauthorized
	}
	return err
}

// Lock the exact bearer used by the request after locking the account so a
// concurrent rotation or logout always wins or loses before the mutation.
func lockAccessSession(ctx context.Context, tx *sql.Tx, user Identity, hash [32]byte) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2
		AND scope = $3 AND access_hash = $4 AND revoked_at IS NULL AND access_expires > statement_timestamp()
		FOR UPDATE`, user.SessionID, user.ID, user.Scope, hash[:]).Scan(&id)
	if IsMissing(err) {
		return ErrUnauthorized
	}
	return err
}

func issueSession(ctx context.Context, tx *sql.Tx, identity Identity, platform string) (Session, error) {
	session, access, refresh := newSession(identity)
	err := tx.QueryRowContext(ctx, `INSERT INTO auth_sessions
		(id, account_id, scope, platform_key, access_hash, refresh_hash, access_expires, refresh_expires)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, statement_timestamp() + $7 * INTERVAL '1 second',
			statement_timestamp() + $8 * INTERVAL '1 second') RETURNING access_expires, refresh_expires`,
		session.SessionID, identity.ID, identity.Scope, platform, access[:], refresh[:],
		int64(accessLifetime/time.Second), int64(refreshLifetime/time.Second)).Scan(&session.AccessExpires, &session.RefreshExpires)
	return session, err
}

func newSession(identity Identity) (Session, [32]byte, [32]byte) {
	var access, refresh [32]byte
	rand.Read(access[:])
	rand.Read(refresh[:])
	return Session{
		Identity: identity, AccessToken: base64.RawURLEncoding.EncodeToString(access[:]),
		RefreshToken: base64.RawURLEncoding.EncodeToString(refresh[:]),
	}, sha256.Sum256(access[:]), sha256.Sum256(refresh[:])
}

func tokenHash(token string) ([32]byte, bool) {
	var bytes [32]byte
	if len(token) != base64.RawURLEncoding.EncodedLen(len(bytes)) {
		return bytes, false
	}
	length, err := base64.RawURLEncoding.Strict().Decode(bytes[:], []byte(token))
	if err != nil || length != len(bytes) {
		return bytes, false
	}
	return sha256.Sum256(bytes[:]), true
}
