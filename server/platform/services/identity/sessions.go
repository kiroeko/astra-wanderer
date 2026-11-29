package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

const (
	AccessLifetime  = 30 * time.Minute
	RefreshLifetime = 30 * 24 * time.Hour
)

var ErrUnauthorized = errors.New("invalid credentials or expired session")

func Authenticate(ctx context.Context, db *sql.DB, accessToken string) (Identity, error) {
	hash, ok := credentials.TokenHash(accessToken)
	if !ok {
		return Identity{}, ErrUnauthorized
	}
	var user Identity
	err := db.QueryRowContext(ctx, `SELECT a.id, a.email, a.username, a.display_name, a.role, a.guest, a.profile_revision::text, s.id, s.scope
		FROM auth_sessions s JOIN accounts a ON a.id = s.account_id
		WHERE s.access_hash = $1 AND s.revoked_at IS NULL AND s.access_expires > statement_timestamp()
		AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`, hash[:]).Scan(
		&user.ID, &user.Email, &user.Username, &user.DisplayName, &user.Role, &user.Guest, &user.ProfileRevision, &user.SessionID, &user.Scope)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrUnauthorized
	}
	return user, err
}

const validRefreshSession = ` FROM auth_sessions s JOIN accounts a ON a.id = s.account_id
	WHERE s.refresh_hash = $1 AND s.revoked_at IS NULL AND s.refresh_expires > statement_timestamp()
	AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())`

func Refresh(ctx context.Context, db *sql.DB, refreshToken string) (Session, error) {
	hash, ok := credentials.TokenHash(refreshToken)
	if !ok {
		return Session{}, ErrUnauthorized
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, err
	}
	defer tx.Rollback()
	var user Identity
	err = tx.QueryRowContext(ctx, `SELECT a.id, a.email, a.username, a.display_name, a.role, a.guest, s.id, s.scope`+
		validRefreshSession+` FOR UPDATE OF a`, hash[:]).Scan(
		&user.ID, &user.Email, &user.Username, &user.DisplayName, &user.Role, &user.Guest, &user.SessionID, &user.Scope)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, err
	}
	if user.Scope == "operator" && user.Role.Level() < Moderator.Level() {
		return Session{}, ErrUnauthorized
	}
	session, access, refresh := newSession(user)
	// The account lock serializes this update with password resets and platform
	// unlink. Recheck the token because the original SELECT can predate a competing refresh.
	err = tx.QueryRowContext(ctx, `UPDATE auth_sessions SET access_hash = $1, refresh_hash = $2,
		access_expires = statement_timestamp() + $3 * INTERVAL '1 second',
		refresh_expires = statement_timestamp() + $4 * INTERVAL '1 second'
		WHERE id = $5 AND refresh_hash = $6 AND revoked_at IS NULL AND refresh_expires > statement_timestamp()
		RETURNING access_expires, refresh_expires`, access[:], refresh[:], int64(AccessLifetime/time.Second),
		int64(RefreshLifetime/time.Second), user.SessionID, hash[:]).Scan(&session.AccessExpires, &session.RefreshExpires)
	if errors.Is(err, sql.ErrNoRows) {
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

func Logout(ctx context.Context, db *sql.DB, user Identity) error {
	_, err := db.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = statement_timestamp()
		WHERE account_id = $1 AND id = $2 AND revoked_at IS NULL`, user.ID, user.SessionID)
	return err
}

// Lock the session after the account so sensitive changes serialize with
// refresh and do not accept a session that has already logged out.
func LockGameSession(ctx context.Context, tx *sql.Tx, user Identity) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2 AND scope = 'game'
		AND revoked_at IS NULL AND access_expires > statement_timestamp() FOR UPDATE`, user.SessionID, user.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}

// Lock the exact bearer used by the request after locking the account so a
// concurrent rotation or logout always wins or loses before the mutation.
func LockAccessSession(ctx context.Context, tx *sql.Tx, user Identity, hash [32]byte) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2
		AND scope = $3 AND access_hash = $4 AND revoked_at IS NULL AND access_expires > statement_timestamp()
		FOR UPDATE`, user.SessionID, user.ID, user.Scope, hash[:]).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}

func IssueSession(ctx context.Context, tx *sql.Tx, identity Identity, platform string) (Session, error) {
	session, access, refresh := newSession(identity)
	err := tx.QueryRowContext(ctx, `INSERT INTO auth_sessions
		(id, account_id, scope, platform_key, access_hash, refresh_hash, access_expires, refresh_expires)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, statement_timestamp() + $7 * INTERVAL '1 second',
			statement_timestamp() + $8 * INTERVAL '1 second') RETURNING access_expires, refresh_expires`,
		session.SessionID, identity.ID, identity.Scope, platform, access[:], refresh[:],
		int64(AccessLifetime/time.Second), int64(RefreshLifetime/time.Second)).Scan(&session.AccessExpires, &session.RefreshExpires)
	return session, err
}

func newSession(identity Identity) (Session, [32]byte, [32]byte) {
	access, accessHash := credentials.NewToken()
	refresh, refreshHash := credentials.NewToken()
	return Session{
		Identity: identity, AccessToken: access, RefreshToken: refresh,
	}, accessHash, refreshHash
}

// RefreshSubject identifies the owner of an unexpired refresh token for hook
// selection. Refresh validates and consumes the actual token independently.
func RefreshSubject(ctx context.Context, db *sql.DB, token string) (Identity, error) {
	hash, valid := credentials.TokenHash(token)
	if !valid {
		return Identity{}, ErrUnauthorized
	}
	var user Identity
	err := db.QueryRowContext(ctx, `SELECT a.id, s.id, s.scope`+validRefreshSession, hash[:]).
		Scan(&user.ID, &user.SessionID, &user.Scope)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrUnauthorized
	}
	return user, err
}
