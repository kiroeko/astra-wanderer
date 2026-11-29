package identity

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

type AccountProofInput struct {
	Password string `json:"password"`
	GuestKey string `json:"guest_key"`
}

type AccountProof struct {
	user   Identity
	access [32]byte
	record []byte
	guest  bool
}

var ErrAccountProofRejected = errors.New("account credential did not match")

func VerifyAccountProof(ctx context.Context, db *sql.DB, passwords *credentials.Passwords,
	user Identity, access [32]byte, input AccountProofInput) (AccountProof, error) {
	if (input.Password == "") == (input.GuestKey == "") {
		return AccountProof{}, postgres.ErrInvalid
	}
	if user.Role != Player {
		return AccountProof{}, ErrForbidden
	}
	proof := AccountProof{user: user, access: access}
	err := db.QueryRowContext(ctx, `SELECT guest, CASE WHEN guest THEN guest_key_hash ELSE password_hash END
		FROM accounts WHERE id = $1 AND role = 'player' AND deletion_requested_at IS NULL`, user.ID).Scan(&proof.guest, &proof.record)
	if postgres.IsMissing(err) {
		return AccountProof{}, ErrUnauthorized
	}
	if err != nil {
		return AccountProof{}, err
	}
	var matches bool
	if proof.guest {
		digest, valid := credentials.TokenHash(input.GuestKey)
		matches = valid && subtle.ConstantTimeCompare(digest[:], proof.record) == 1
	} else if credentials.ValidPassword(input.Password) {
		matches, err = passwords.Matches(ctx, input.Password, proof.record)
	}
	if err != nil {
		return AccountProof{}, err
	}
	if !matches {
		return AccountProof{}, ErrAccountProofRejected
	}
	return proof, nil
}

func (p AccountProof) AccountID() string { return p.user.ID }

// CheckTx rechecks the exact credential and access token after expensive
// password verification, either in a read snapshot or under the account lock.
func (p AccountProof) CheckTx(ctx context.Context, tx *sql.Tx, lock bool) error {
	credential := `SELECT id FROM accounts WHERE id = $1 AND role = 'player' AND deletion_requested_at IS NULL
		AND guest = $2 AND (CASE WHEN guest THEN guest_key_hash ELSE password_hash END) = $3
		AND (banned_until IS NULL OR banned_until <= statement_timestamp())`
	session := `SELECT id FROM auth_sessions WHERE id = $1 AND account_id = $2 AND access_hash = $3
		AND scope = 'game' AND revoked_at IS NULL AND access_expires > statement_timestamp()`
	if lock {
		credential += ` FOR UPDATE`
		session += ` FOR UPDATE`
	}
	var id string
	if err := tx.QueryRowContext(ctx, credential, p.user.ID, p.guest, p.record).Scan(&id); err != nil {
		if postgres.IsMissing(err) {
			return ErrAccountProofRejected
		}
		return err
	}
	err := tx.QueryRowContext(ctx, session, p.user.SessionID, p.user.ID, p.access[:]).Scan(&id)
	if postgres.IsMissing(err) {
		return ErrUnauthorized
	}
	return err
}
