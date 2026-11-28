package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"net/http"
	"strings"
	"time"
)

const operatorInvitationLifetime = 24 * time.Hour

var errOperatorInvitation = &HTTPError{http.StatusBadRequest, "invalid_operator_invitation", "operator invitation is invalid or expired"}

type operatorInvitationInput struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Role        Role   `json:"role"`
	Template    string `json:"template"`
	MFARequired bool   `json:"mfa_required"`
}

type operatorInvitation struct {
	operatorInvitationInput
	ID      string    `json:"id"`
	Expires time.Time `json:"expires_at"`
}

type operatorInvitationGrant struct {
	Invitation operatorInvitation `json:"invitation"`
	Code       string             `json:"code"`
}

func (s *Store) inviteOperator(ctx context.Context, actor Identity, input operatorInvitationInput) (operatorInvitationGrant, error) {
	mail, valid := normalizeEmail(input.Email)
	input.Email, input.DisplayName = mail, strings.TrimSpace(input.DisplayName)
	if !valid || !validName(input.DisplayName) || input.Role != Moderator && input.Role != Operator ||
		input.Template != "" && !ValidKey(input.Template, 48) {
		return operatorInvitationGrant{}, ErrInvalid
	}
	invite := operatorInvitation{operatorInvitationInput: input, ID: rand.Text()}
	var token [32]byte
	rand.Read(token[:])
	hash := sha256.Sum256(token[:])
	return InTx(ctx, s, func(tx *sql.Tx) (operatorInvitationGrant, error) {
		if err := ensureInvitationRecipientAvailable(ctx, tx, mail); err != nil {
			return operatorInvitationGrant{}, err
		}
		revision, err := invitationTemplateRevision(ctx, tx, input.Template)
		if err != nil {
			return operatorInvitationGrant{}, err
		}
		// Reissue retires both the old code and its cancellation handle.
		err = tx.QueryRowContext(ctx, `INSERT INTO operator_invitations
			(email, id, inviter_id, display_name, role, template_key, template_revision, mfa_required, token_hash, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, statement_timestamp() + $10 * INTERVAL '1 second')
			ON CONFLICT (email) DO UPDATE SET id = EXCLUDED.id, inviter_id = EXCLUDED.inviter_id,
				display_name = EXCLUDED.display_name, role = EXCLUDED.role, template_key = EXCLUDED.template_key,
				template_revision = EXCLUDED.template_revision, mfa_required = EXCLUDED.mfa_required,
				token_hash = EXCLUDED.token_hash, expires_at = EXCLUDED.expires_at RETURNING expires_at`,
			mail, invite.ID, actor.ID, input.DisplayName, input.Role, input.Template, revision, input.MFARequired, hash[:], int64(operatorInvitationLifetime/time.Second)).Scan(&invite.Expires)
		if err != nil {
			return operatorInvitationGrant{}, err
		}
		// A concurrent redemption may have created the account while our upsert waited
		// for its invitation row. This statement reads the committed result under READ COMMITTED.
		if err := ensureInvitationRecipientAvailable(ctx, tx, mail); err != nil {
			return operatorInvitationGrant{}, err
		}
		grant := operatorInvitationGrant{Invitation: invite, Code: base64.RawURLEncoding.EncodeToString(token[:])}
		return grant, writeCompletedAudit(ctx, tx, actor.ID, "invite_operator", invite.ID, invite)
	})
}

func ensureInvitationRecipientAvailable(ctx context.Context, tx *sql.Tx, email string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE email = $1)`, email).Scan(&exists); err != nil {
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
	if IsMissing(err) {
		err = ErrNotFound
	}
	return revision, err
}

func (s *Store) redeemOperatorInvitation(ctx context.Context, code, password string, factors bool) error {
	hash, valid := tokenHash(code)
	if !valid {
		return errOperatorInvitation
	}
	if !validPassword(password) {
		return ErrInvalid
	}
	var email string
	err := s.db.QueryRowContext(ctx, `SELECT email FROM operator_invitations WHERE token_hash = $1 AND expires_at > statement_timestamp()`, hash[:]).Scan(&email)
	if IsMissing(err) {
		return errOperatorInvitation
	}
	if err != nil {
		return err
	}
	passwordRecord, err := s.passwordRecord(ctx, password)
	if err != nil {
		return err
	}
	_, err = InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		account := Account{ID: rand.Text(), Email: email}
		var id, template, revision string
		var mfaRequired bool
		err := tx.QueryRowContext(ctx, `SELECT id, display_name, role, template_key, template_revision, mfa_required
			FROM operator_invitations WHERE email = $1 AND token_hash = $2 AND expires_at > statement_timestamp() FOR UPDATE`, email, hash[:]).
			Scan(&id, &account.DisplayName, &account.Role, &template, &revision, &mfaRequired)
		if IsMissing(err) {
			return struct{}{}, errOperatorInvitation
		}
		if err != nil {
			return struct{}{}, err
		}
		if mfaRequired && !factors {
			return struct{}{}, errOperatorMFAUnavailable
		}
		current, err := invitationTemplateRevision(ctx, tx, template)
		if err == ErrNotFound || err == nil && current != revision {
			return struct{}{}, errOperatorInvitation
		}
		if err != nil {
			return struct{}{}, err
		}
		if err := insertAccount(ctx, tx, account, passwordRecord, template, mfaRequired); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM operator_invitations WHERE email = $1", email); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, account.ID, "redeem_operator_invitation", id, map[string]string{"account_id": account.ID})
	})
	return err
}

func (s *Store) revokeOperatorInvitation(ctx context.Context, actor Identity, id string) error {
	if !validOperatorID(id) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, "DELETE FROM operator_invitations WHERE id = $1", id)
		if err != nil {
			return struct{}{}, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return struct{}{}, err
		}
		if count == 0 {
			return struct{}{}, ErrNotFound
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, actor.ID, "revoke_operator_invitation", id, struct{}{})
	})
	return err
}

type operatorInvitationPage struct {
	Invitations []operatorInvitation `json:"invitations"`
	Next        string               `json:"next,omitempty"`
}

func (s *Store) listOperatorInvitations(ctx context.Context, after string, limit int) (operatorInvitationPage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, email, display_name, role, template_key, mfa_required, expires_at
		FROM operator_invitations WHERE id > $1 AND expires_at > statement_timestamp() ORDER BY id LIMIT $2`, after, limit+1)
	if err != nil {
		return operatorInvitationPage{}, err
	}
	defer rows.Close()
	page := operatorInvitationPage{Invitations: make([]operatorInvitation, 0, limit)}
	for rows.Next() {
		var invite operatorInvitation
		if err := rows.Scan(&invite.ID, &invite.Email, &invite.DisplayName, &invite.Role, &invite.Template, &invite.MFARequired, &invite.Expires); err != nil {
			return operatorInvitationPage{}, err
		}
		if len(page.Invitations) == limit {
			page.Next = page.Invitations[limit-1].ID
			break
		}
		page.Invitations = append(page.Invitations, invite)
	}
	return page, rows.Err()
}

func (s *Store) pruneOperatorInvitations(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM operator_invitations WHERE email IN (
		SELECT email FROM operator_invitations WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at, email LIMIT 128 FOR UPDATE SKIP LOCKED)`)
	return err
}
