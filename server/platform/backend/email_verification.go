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

const emailVerificationPath = "/v1/accounts/email-verification"

var (
	errEmailVerificationUnavailable = &HTTPError{Status: http.StatusServiceUnavailable, Code: "email_verification_unavailable", Message: "email verification delivery is unavailable"}
	errInvalidEmailVerificationCode = &HTTPError{Status: http.StatusBadRequest, Code: "invalid_email_verification_code", Message: "email verification code is invalid or expired"}
)

type EmailVerificationSender func(ctx context.Context, recipient, code string) error

type emailVerificationRequest struct {
	account string
	email   string
}

type emailVerificationView struct {
	Available  bool       `json:"available"`
	Verified   bool       `json:"verified"`
	VerifiedAt *time.Time `json:"verified_at,omitempty"`
}

func (s *Store) emailVerification(ctx context.Context, account string, deliveryEnabled bool) (emailVerificationView, error) {
	var hasEmail bool
	var verifiedAt sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT a.email <> '', v.verified_at FROM accounts a
		LEFT JOIN account_email_verifications v ON v.account_id = a.id AND v.email = a.email WHERE a.id = $1`,
		account).Scan(&hasEmail, &verifiedAt)
	if IsMissing(err) {
		return emailVerificationView{}, ErrUnauthorized
	}
	view := emailVerificationView{Available: deliveryEnabled && hasEmail, Verified: verifiedAt.Valid}
	if verifiedAt.Valid {
		view.VerifiedAt = &verifiedAt.Time
	}
	return view, err
}

func (s *Store) startEmailVerification(ctx context.Context, request emailVerificationRequest) (string, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (string, error) {
		var email string
		err := tx.QueryRowContext(ctx, `SELECT email FROM accounts WHERE id = $1 AND email = $2 AND email <> ''
			AND (banned_until IS NULL OR banned_until <= statement_timestamp()) FOR UPDATE`, request.account, request.email).Scan(&email)
		if IsMissing(err) {
			return "", nil // The requested address or account eligibility changed before delivery.
		}
		if err != nil {
			return "", err
		}
		var blocked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM account_email_verifications
			WHERE account_id = $1 AND email = $2 AND (verified_at IS NOT NULL OR created_at > statement_timestamp() - INTERVAL '1 minute'))`,
			request.account, email).Scan(&blocked); err != nil || blocked {
			return "", err
		}
		var random [32]byte
		rand.Read(random[:])
		hash := sha256.Sum256(random[:])
		_, err = tx.ExecContext(ctx, `INSERT INTO account_email_verifications (account_id, email, token_hash, expires_at)
			VALUES ($1, $2, $3, statement_timestamp() + INTERVAL '20 minutes') ON CONFLICT (account_id) DO UPDATE SET
			email = EXCLUDED.email, token_hash = EXCLUDED.token_hash, expires_at = EXCLUDED.expires_at,
			created_at = EXCLUDED.created_at, verified_at = NULL`, request.account, email, hash[:])
		return base64.RawURLEncoding.EncodeToString(random[:]), err
	})
}

func (s *Store) confirmEmailVerification(ctx context.Context, user Identity, code string) error {
	hash, ok := tokenHash(strings.TrimSpace(code))
	if !ok {
		return errInvalidEmailVerificationCode
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		var email string
		err := tx.QueryRowContext(ctx, `SELECT email FROM accounts WHERE id = $1
			AND (banned_until IS NULL OR banned_until <= statement_timestamp()) FOR UPDATE`, user.ID).Scan(&email)
		if IsMissing(err) {
			return struct{}{}, ErrUnauthorized
		}
		if err != nil {
			return struct{}{}, err
		}
		if err := lockGameSession(ctx, tx, user); err != nil {
			return struct{}{}, err
		}
		var verifiedAt sql.NullTime
		err = tx.QueryRowContext(ctx, `SELECT verified_at FROM account_email_verifications
			WHERE account_id = $1 AND email = $2 AND token_hash = $3 AND expires_at > statement_timestamp()
			FOR UPDATE`, user.ID, email, hash[:]).Scan(&verifiedAt)
		if IsMissing(err) {
			return struct{}{}, errInvalidEmailVerificationCode
		}
		if err != nil || verifiedAt.Valid {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE account_email_verifications SET verified_at = statement_timestamp() WHERE account_id = $1`, user.ID)
		return struct{}{}, err
	})
	return err
}

func (s *Store) pruneEmailVerification(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM account_email_verifications WHERE account_id IN (
		SELECT account_id FROM account_email_verifications WHERE verified_at IS NULL AND expires_at <= statement_timestamp()
		ORDER BY expires_at, account_id LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}

func (a *API) registerEmailVerificationRoutes() {
	a.Protect("GET "+emailVerificationPath, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		view, err := a.store.emailVerification(r.Context(), user.ID, a.emailVerificationSender != nil)
		if err != nil {
			return err
		}
		return Respond(w, view, nil)
	})
	a.handle("POST "+emailVerificationPath+"/requests", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		user, err := a.authenticate(r, "game")
		if err != nil {
			return err
		}
		if a.emailVerificationSender == nil {
			return errEmailVerificationUnavailable
		}
		if user.Email == "" {
			return ErrConflict
		}
		select {
		case a.emailVerificationRequests <- emailVerificationRequest{account: user.ID, email: user.Email}:
			return emptyResponse(w, nil)
		default:
			return errRateLimited
		}
	}))
	a.Protect("POST "+emailVerificationPath, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Code string `json:"code"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, a.store.confirmEmailVerification(r.Context(), user, input.Code))
	})
}

func (a *API) runEmailVerificationDelivery(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-a.emailVerificationRequests:
			if ctx.Err() != nil {
				return
			}
			a.deliverEmailVerification(ctx, request)
		}
	}
}

func (a *API) deliverEmailVerification(ctx context.Context, request emailVerificationRequest) {
	work, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	code, err := a.store.startEmailVerification(work, request)
	if err != nil {
		if ctx.Err() == nil {
			a.logger.Warn("Could not prepare email verification")
		}
		return
	}
	if code != "" && a.emailVerificationSender(work, request.email, code) != nil && ctx.Err() == nil {
		a.logger.Warn("Could not deliver email verification")
	}
}
