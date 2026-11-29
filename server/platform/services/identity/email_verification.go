package identity

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

var ErrInvalidEmailVerificationCode = errors.New("email verification code is invalid or expired")

// EmailProof describes proof of the account's current email address.
type EmailProof struct {
	HasEmail   bool
	VerifiedAt *time.Time
}

func EmailVerification(ctx context.Context, db *sql.DB, account string) (EmailProof, error) {
	var hasEmail bool
	var verifiedAt sql.NullTime
	err := db.QueryRowContext(ctx, `SELECT a.email <> '', v.verified_at FROM accounts a
		LEFT JOIN account_email_verifications v ON v.account_id = a.id AND v.email = a.email WHERE a.id = $1`,
		account).Scan(&hasEmail, &verifiedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return EmailProof{}, ErrUnauthorized
	}
	view := EmailProof{HasEmail: hasEmail}
	if verifiedAt.Valid {
		view.VerifiedAt = &verifiedAt.Time
	}
	return view, err
}

func StartEmailVerification(ctx context.Context, db *sql.DB, account, expectedEmail string) (string, error) {
	return transact(ctx, db, func(tx *sql.Tx) (string, error) {
		var email string
		err := tx.QueryRowContext(ctx, `SELECT email FROM accounts WHERE id = $1 AND email = $2 AND email <> ''
			AND (banned_until IS NULL OR banned_until <= statement_timestamp()) FOR UPDATE`, account, expectedEmail).Scan(&email)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil // The requested address or account eligibility changed before delivery.
		}
		if err != nil {
			return "", err
		}
		var blocked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM account_email_verifications
			WHERE account_id = $1 AND email = $2 AND (verified_at IS NOT NULL OR created_at > statement_timestamp() - INTERVAL '1 minute'))`,
			account, email).Scan(&blocked); err != nil || blocked {
			return "", err
		}
		code, hash := credentials.NewToken()
		_, err = tx.ExecContext(ctx, `INSERT INTO account_email_verifications (account_id, email, token_hash, expires_at)
			VALUES ($1, $2, $3, statement_timestamp() + INTERVAL '20 minutes') ON CONFLICT (account_id) DO UPDATE SET
			email = EXCLUDED.email, token_hash = EXCLUDED.token_hash, expires_at = EXCLUDED.expires_at,
			created_at = EXCLUDED.created_at, verified_at = NULL`, account, email, hash[:])
		return code, err
	})
}

func ConfirmEmailVerification(ctx context.Context, db *sql.DB, user Identity, code string) error {
	hash, ok := credentials.TokenHash(strings.TrimSpace(code))
	if !ok {
		return ErrInvalidEmailVerificationCode
	}
	_, err := transact(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		var email string
		err := tx.QueryRowContext(ctx, `SELECT email FROM accounts WHERE id = $1
			AND (banned_until IS NULL OR banned_until <= statement_timestamp()) FOR UPDATE`, user.ID).Scan(&email)
		if errors.Is(err, sql.ErrNoRows) {
			return struct{}{}, ErrUnauthorized
		}
		if err != nil {
			return struct{}{}, err
		}
		if err := LockGameSession(ctx, tx, user); err != nil {
			return struct{}{}, err
		}
		var verifiedAt sql.NullTime
		err = tx.QueryRowContext(ctx, `SELECT verified_at FROM account_email_verifications
			WHERE account_id = $1 AND email = $2 AND token_hash = $3 AND expires_at > statement_timestamp()
			FOR UPDATE`, user.ID, email, hash[:]).Scan(&verifiedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return struct{}{}, ErrInvalidEmailVerificationCode
		}
		if err != nil || verifiedAt.Valid {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE account_email_verifications SET verified_at = statement_timestamp() WHERE account_id = $1`, user.ID)
		return struct{}{}, err
	})
	return err
}

func PruneExpiredEmailVerifications(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM account_email_verifications WHERE account_id IN (
		SELECT account_id FROM account_email_verifications WHERE verified_at IS NULL AND expires_at <= statement_timestamp()
		ORDER BY expires_at, account_id LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}
