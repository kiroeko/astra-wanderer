package staff

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

const operatorInvitationLifetime = 24 * time.Hour

var (
	ErrInvalidInvitation        = errors.New("operator invitation is invalid or expired")
	ErrInvitationMFAUnavailable = errors.New("operator authenticator service unavailable")
)

type InvitationInput struct {
	Username    string        `json:"username"`
	Email       string        `json:"email,omitempty"`
	DisplayName string        `json:"display_name"`
	Role        identity.Role `json:"role"`
	Template    string        `json:"template"`
	MFARequired bool          `json:"mfa_required"`
}

type Invitation struct {
	InvitationInput
	ID      string    `json:"id"`
	Expires time.Time `json:"expires_at"`
}

type InvitationGrant struct {
	Invitation Invitation `json:"invitation"`
	Code       string     `json:"code"`
}

func IssueInvitationTx(ctx context.Context, tx *sql.Tx, inviter string, input InvitationInput) (InvitationGrant, error) {
	username, userOK := identity.NormalizeUsername(input.Username)
	email, emailOK := identity.NormalizeOptionalEmail(input.Email)
	input.Username, input.Email, input.DisplayName = username, email, strings.TrimSpace(input.DisplayName)
	if !userOK || !emailOK || !keys.ValidDisplayName(input.DisplayName) || input.Role != identity.Moderator && input.Role != identity.Operator ||
		input.Template != "" && !keys.Valid(input.Template, 48) {
		return InvitationGrant{}, ErrInvalid
	}
	invite := Invitation{InvitationInput: input, ID: rand.Text()}
	code, hash := credentials.NewToken()
	if err := ensureInvitationRecipientAvailable(ctx, tx, username, email); err != nil {
		return InvitationGrant{}, err
	}
	revision, err := invitationTemplateRevision(ctx, tx, input.Template)
	if err != nil {
		return InvitationGrant{}, err
	}
	if email != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM operator_invitations WHERE email = $1 AND email <> ''
				AND username <> $2 AND expires_at <= statement_timestamp()`, email, username); err != nil {
			return InvitationGrant{}, err
		}
	}
	// Reissue retires both the old code and its cancellation handle.
	err = tx.QueryRowContext(ctx, `INSERT INTO operator_invitations
			(username, email, id, inviter_id, display_name, role, template_key, template_revision, mfa_required, token_hash, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, statement_timestamp() + $11 * INTERVAL '1 second')
			ON CONFLICT (username) DO UPDATE SET email = EXCLUDED.email, id = EXCLUDED.id, inviter_id = EXCLUDED.inviter_id,
				display_name = EXCLUDED.display_name, role = EXCLUDED.role, template_key = EXCLUDED.template_key,
				template_revision = EXCLUDED.template_revision, mfa_required = EXCLUDED.mfa_required,
				token_hash = EXCLUDED.token_hash, expires_at = EXCLUDED.expires_at RETURNING expires_at`,
		username, email, invite.ID, inviter, input.DisplayName, input.Role, input.Template, revision,
		input.MFARequired, hash[:], int64(operatorInvitationLifetime/time.Second)).Scan(&invite.Expires)
	if err != nil {
		if sqlState(err) == "23505" {
			return InvitationGrant{}, ErrConflict
		}
		return InvitationGrant{}, err
	}
	// A concurrent redemption may have created the account while our upsert waited
	// for its invitation row. This statement reads the committed result under READ COMMITTED.
	if err := ensureInvitationRecipientAvailable(ctx, tx, username, email); err != nil {
		return InvitationGrant{}, err
	}
	return InvitationGrant{Invitation: invite, Code: code}, nil
}

func ensureInvitationRecipientAvailable(ctx context.Context, tx *sql.Tx, username, email string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE (username = $1 AND username <> '')
		OR (email = $2 AND email <> ''))`, username, email).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrConflict
	}
	return nil
}

func invitationTemplateRevision(ctx context.Context, tx *sql.Tx, key string) (string, error) {
	if key == "" {
		return "", nil
	}
	var revision string
	err := tx.QueryRowContext(ctx, "SELECT revision FROM operator_acl_templates WHERE template_key = $1 FOR SHARE", key).Scan(&revision)
	if isMissing(err) {
		err = ErrNotFound
	}
	return revision, err
}

// RedeemInvitation binds a valid invitation to a new identity. The audit
// effect shares the account/ticket transaction.
func RedeemInvitation(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, code, password string,
	factors bool, audit func(context.Context, *sql.Tx, string, string) error) error {
	hash, valid := credentials.TokenHash(code)
	if !valid {
		return ErrInvalidInvitation
	}
	if !credentials.ValidPassword(password) {
		return ErrInvalid
	}
	var username string
	err := db.QueryRowContext(ctx, `SELECT username FROM operator_invitations WHERE token_hash = $1 AND expires_at > statement_timestamp()`, hash[:]).Scan(&username)
	if isMissing(err) {
		return ErrInvalidInvitation
	}
	if err != nil {
		return err
	}
	passwordRecord, err := passwords.Record(ctx, password)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := redeemInvitationTx(ctx, tx, username, hash, passwordRecord, factors, audit); err != nil {
		return err
	}
	return tx.Commit()
}

func redeemInvitationTx(ctx context.Context, tx *sql.Tx, username string, hash [32]byte, passwordRecord []byte,
	factors bool, audit func(context.Context, *sql.Tx, string, string) error) error {
	account := identity.Account{ID: rand.Text(), Username: username}
	var id, template, revision string
	var mfaRequired bool
	err := tx.QueryRowContext(ctx, `SELECT id, email, display_name, role, template_key, template_revision, mfa_required
			FROM operator_invitations WHERE username = $1 AND token_hash = $2 AND expires_at > statement_timestamp() FOR UPDATE`, username, hash[:]).
		Scan(&id, &account.Email, &account.DisplayName, &account.Role, &template, &revision, &mfaRequired)
	if isMissing(err) {
		return ErrInvalidInvitation
	}
	if err != nil {
		return err
	}
	if mfaRequired && !factors {
		return ErrInvitationMFAUnavailable
	}
	current, err := invitationTemplateRevision(ctx, tx, template)
	if err == ErrNotFound || err == nil && current != revision {
		return ErrInvalidInvitation
	}
	if err != nil {
		return err
	}
	if err := identity.InsertAccount(ctx, tx, account, passwordRecord, template, mfaRequired); err != nil {
		if sqlState(err) == "23505" {
			return ErrConflict
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM operator_invitations WHERE username = $1", username); err != nil {
		return err
	}
	if audit != nil {
		return audit(ctx, tx, id, account.ID)
	}
	return nil
}

func RevokeInvitationTx(ctx context.Context, tx *sql.Tx, id string) error {
	if !validRevision(id) {
		return ErrInvalid
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM operator_invitations WHERE id = $1", id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrNotFound
	}
	return nil
}

type InvitationPage struct {
	Invitations []Invitation `json:"invitations"`
	Next        string       `json:"next,omitempty"`
}

func ListInvitations(ctx context.Context, db *sql.DB, after string, limit int) (InvitationPage, error) {
	if after != "" && !keys.Valid(after, 64) || limit < 1 || limit > 100 {
		return InvitationPage{}, ErrInvalid
	}
	rows, err := db.QueryContext(ctx, `SELECT id, username, email, display_name, role, template_key, mfa_required, expires_at
		FROM operator_invitations WHERE id > $1 AND expires_at > statement_timestamp() ORDER BY id LIMIT $2`, after, limit+1)
	if err != nil {
		return InvitationPage{}, err
	}
	defer rows.Close()
	page := InvitationPage{Invitations: make([]Invitation, 0, limit)}
	for rows.Next() {
		var invite Invitation
		if err := rows.Scan(&invite.ID, &invite.Username, &invite.Email, &invite.DisplayName, &invite.Role,
			&invite.Template, &invite.MFARequired, &invite.Expires); err != nil {
			return InvitationPage{}, err
		}
		if len(page.Invitations) == limit {
			page.Next = page.Invitations[limit-1].ID
			break
		}
		page.Invitations = append(page.Invitations, invite)
	}
	return page, rows.Err()
}

func PruneExpiredInvitations(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM operator_invitations WHERE username IN (
		SELECT username FROM operator_invitations WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at, username LIMIT 128 FOR UPDATE SKIP LOCKED)`)
	return err
}
