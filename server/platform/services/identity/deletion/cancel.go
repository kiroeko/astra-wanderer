package deletion

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

// Cancel verifies a second credential because a pending player cannot log in.
// The receipt binds proof to the particular request, including during retries.
func (s *Service) Cancel(ctx context.Context, receipt [32]byte, input identity.AccountProofInput) (Status, error) {
	if (input.Password == "") == (input.GuestKey == "") {
		return Status{}, postgres.ErrInvalid
	}
	status, err := s.ByReceipt(ctx, receipt)
	if err != nil || status.State == "cancelled" {
		return status, err
	}
	if status.State != "cooldown" {
		return Status{}, postgres.ErrConflict
	}
	var account string
	var guest bool
	var credential []byte
	err = s.db.QueryRowContext(ctx, `SELECT a.id, a.guest, CASE WHEN a.guest THEN a.guest_key_hash ELSE a.password_hash END
		FROM account_deletions d JOIN accounts a ON a.id = d.account_id WHERE d.request_hash = $1`,
		receipt[:]).Scan(&account, &guest, &credential)
	if postgres.IsMissing(err) || errors.Is(err, ErrNotFound) {
		return s.cancelledReceipt(ctx, receipt)
	}
	if err != nil {
		return Status{}, err
	}
	matches := false
	if guest {
		digest, valid := credentials.TokenHash(input.GuestKey)
		matches = valid && subtle.ConstantTimeCompare(digest[:], credential) == 1
	} else if credentials.ValidPassword(input.Password) {
		matches, err = s.passwords.Matches(ctx, input.Password, credential)
	}
	if err != nil {
		return Status{}, err
	}
	if !matches {
		return Status{}, identity.ErrAccountProofRejected
	}
	status, err = postgres.InTx(ctx, s.db, func(tx *sql.Tx) (Status, error) {
		var locked string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND role = 'player'
			AND deletion_requested_at IS NOT NULL AND guest = $2
			AND (CASE WHEN guest THEN guest_key_hash ELSE password_hash END) = $3 FOR UPDATE`,
			account, guest, credential).Scan(&locked); err != nil {
			return Status{}, err
		}
		result, err := scanStatus(tx.QueryRowContext(ctx, `UPDATE account_deletions
			SET account_id = NULL, cancelled_at = clock_timestamp()
			WHERE request_hash = $1 AND account_id = $2 AND cancel_until > clock_timestamp()
			RETURNING `+statusColumns, receipt[:], account))
		if err != nil {
			return Status{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE accounts SET deletion_requested_at = NULL WHERE id = $1`, account)
		return result, err
	})
	if postgres.IsMissing(err) || errors.Is(err, ErrNotFound) {
		return s.cancelledReceipt(ctx, receipt)
	}
	return status, err
}

func (s *Service) cancelledReceipt(ctx context.Context, receipt [32]byte) (Status, error) {
	status, err := s.ByReceipt(ctx, receipt)
	if err != nil || status.State == "cancelled" {
		return status, err
	}
	return Status{}, postgres.ErrConflict
}
