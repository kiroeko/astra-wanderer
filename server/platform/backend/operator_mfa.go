package backend

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	operatorPeriod       = 30 * time.Second
	operatorCodeAttempts = 5
)

var (
	errOperatorCodeRequired   = &HTTPError{http.StatusUnauthorized, "mfa_required", "authenticator or recovery code required"}
	errOperatorSetupRequired  = &HTTPError{http.StatusForbidden, "mfa_setup_required", "an authenticator must be enrolled"}
	errOperatorMFAUnavailable = &HTTPError{http.StatusServiceUnavailable, "mfa_unavailable", "operator authenticator service unavailable"}
)

// OperatorMFA seals authenticator seeds using a deployment key shared by the
// hosts that accept operator sessions.
type OperatorMFA struct {
	aead cipher.AEAD
}

func NewOperatorMFA(key []byte) (*OperatorMFA, error) {
	if len(key) != 32 {
		return nil, ErrInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	seal, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &OperatorMFA{aead: seal}, nil
}

type operatorFactor struct {
	seed       []byte
	enabled    bool
	required   bool
	counter    int64
	failures   int
	window     sql.NullTime
	challenge  []byte
	credential []byte
	expires    sql.NullTime
}

func readOperatorFactor(ctx context.Context, tx *sql.Tx, account string) (operatorFactor, error) {
	var factor operatorFactor
	err := tx.QueryRowContext(ctx, `SELECT a.operator_mfa_required, f.seed, COALESCE(f.enabled, FALSE),
		COALESCE(f.last_counter, -1), COALESCE(f.failed_attempts, 0), f.attempt_until,
		f.challenge_hash, f.credential_hash, f.challenge_expires FROM accounts a
		LEFT JOIN operator_factors f ON f.account_id = a.id WHERE a.id = ? FOR UPDATE`,
		account).Scan(&factor.required, &factor.seed, &factor.enabled, &factor.counter, &factor.failures, &factor.window,
		&factor.challenge, &factor.credential, &factor.expires)
	return factor, err
}

func lockOperatorAccount(ctx context.Context, tx *sql.Tx, id string) (Account, []byte, time.Time, error) {
	var account Account
	var record []byte
	var now time.Time
	err := tx.QueryRowContext(ctx, `SELECT id, email, display_name, role, password_hash, UTC_TIMESTAMP(6)
		FROM accounts WHERE id = ? AND (banned_until IS NULL OR banned_until <= UTC_TIMESTAMP(6)) FOR UPDATE`,
		id).Scan(&account.ID, &account.Email, &account.DisplayName, &account.Role, &record, &now)
	if IsMissing(err) || err == nil && roleLevel(account.Role) < roleLevel(Moderator) {
		return Account{}, nil, time.Time{}, ErrUnauthorized
	}
	return account, record, now, err
}

func issueOperatorSession(ctx context.Context, tx *sql.Tx, account Account) (Session, error) {
	session, access, refresh := newSession(Identity{Account: account, SessionID: rand.Text(), Scope: "operator"})
	_, err := tx.ExecContext(ctx, `INSERT INTO auth_sessions
		(id, account_id, scope, access_hash, refresh_hash, access_expires, refresh_expires)
		VALUES (?, ?, 'operator', ?, ?, ?, ?)`, session.SessionID, account.ID, access[:], refresh[:],
		session.AccessExpires, session.RefreshExpires)
	return session, err
}

func operatorCode(seed []byte, counter int64) string {
	var input [8]byte
	binary.BigEndian.PutUint64(input[:], uint64(counter))
	mac := hmac.New(sha1.New, seed)
	mac.Write(input[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	number := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", number%1_000_000)
}

func acceptedCounter(seed []byte, code string, now time.Time, last int64) (int64, bool) {
	if len(code) != 6 {
		return 0, false
	}
	current := now.Unix() / int64(operatorPeriod/time.Second)
	match := int64(-1)
	for counter := current - 1; counter <= current+1; counter++ {
		if subtle.ConstantTimeCompare([]byte(operatorCode(seed, counter)), []byte(code)) == 1 && counter > last {
			match = counter
		}
	}
	return match, match >= 0
}

func (f operatorFactor) limited(now time.Time) bool {
	return f.window.Valid && now.Before(f.window.Time) && f.failures >= operatorCodeAttempts
}

func (f operatorFactor) failure(ctx context.Context, tx *sql.Tx, account string, now time.Time) error {
	failures, until := f.failures, f.window.Time
	if !now.Before(until) {
		failures, until = 0, now.Add(5*time.Minute)
	}
	_, err := tx.ExecContext(ctx, "UPDATE operator_factors SET failed_attempts = ?, attempt_until = ? WHERE account_id = ?",
		failures+1, until, account)
	return err
}

type operatorLoginResult struct {
	session Session
	denied  bool
}

func (s *Store) loginOperator(ctx context.Context, mfa *OperatorMFA, email, password, code string) (Session, error) {
	account, expected, err := s.verifyPassword(ctx, email, password)
	if err != nil {
		return Session{}, err
	}
	out, err := InTx(ctx, s, func(tx *sql.Tx) (operatorLoginResult, error) {
		current, record, now, err := lockOperatorAccount(ctx, tx, account.ID)
		if err != nil {
			return operatorLoginResult{}, err
		}
		if subtle.ConstantTimeCompare(expected, record) != 1 {
			return operatorLoginResult{}, ErrUnauthorized
		}
		factor, err := readOperatorFactor(ctx, tx, current.ID)
		if err != nil {
			return operatorLoginResult{}, err
		}
		if factor.enabled {
			if mfa == nil {
				return operatorLoginResult{}, errOperatorMFAUnavailable
			}
			if code == "" {
				return operatorLoginResult{}, errOperatorCodeRequired
			}
			if factor.limited(now) {
				return operatorLoginResult{}, errRateLimited
			}
			ok, err := mfa.useCode(ctx, tx, current.ID, factor, now, code)
			if err != nil {
				return operatorLoginResult{}, err
			}
			if !ok {
				return operatorLoginResult{denied: true}, factor.failure(ctx, tx, current.ID, now)
			}
		} else if factor.required {
			if mfa == nil {
				return operatorLoginResult{}, errOperatorMFAUnavailable
			}
			return operatorLoginResult{}, errOperatorSetupRequired
		}
		session, err := issueOperatorSession(ctx, tx, current)
		return operatorLoginResult{session: session}, err
	})
	if out.denied && err == nil {
		err = ErrUnauthorized
	}
	return out.session, err
}

func (mfa *OperatorMFA) useCode(ctx context.Context, tx *sql.Tx, account string, factor operatorFactor, now time.Time, code string) (bool, error) {
	code = strings.TrimSpace(code)
	if len(code) == 26 {
		digest := sha256.Sum256([]byte(strings.ToUpper(code)))
		res, err := tx.ExecContext(ctx, `DELETE FROM operator_recovery_codes WHERE account_id = ? AND code_hash = ?`, account, digest[:])
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return false, err
		}
	} else {
		seed, err := mfa.aead.Open(nil, nil, factor.seed, []byte(account))
		if err != nil {
			return false, errOperatorMFAUnavailable
		}
		counter, ok := acceptedCounter(seed, code, now, factor.counter)
		if !ok {
			return false, nil
		}
		if _, err := tx.ExecContext(ctx, "UPDATE operator_factors SET last_counter = ? WHERE account_id = ?", counter, account); err != nil {
			return false, err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE operator_factors SET failed_attempts = 0, attempt_until = NULL WHERE account_id = ?`, account)
	return err == nil, err
}

type operatorEnrollment struct {
	Secret    string    `json:"secret"`
	Challenge string    `json:"challenge"`
	Expires   time.Time `json:"expires_at"`
}

type operatorEnrollmentResult struct {
	Session       Session  `json:"session"`
	RecoveryCodes []string `json:"recovery_codes"`
	denied        bool
}

func (s *Store) beginOperatorEnrollment(ctx context.Context, mfa *OperatorMFA, email, password string) (operatorEnrollment, error) {
	if mfa == nil {
		return operatorEnrollment{}, errOperatorMFAUnavailable
	}
	account, expected, err := s.verifyPassword(ctx, email, password)
	if err != nil {
		return operatorEnrollment{}, err
	}
	var seed [20]byte
	var token [32]byte
	rand.Read(seed[:])
	rand.Read(token[:])
	challenge, credential := sha256.Sum256(token[:]), sha256.Sum256(expected)
	return InTx(ctx, s, func(tx *sql.Tx) (operatorEnrollment, error) {
		current, record, now, err := lockOperatorAccount(ctx, tx, account.ID)
		if err != nil {
			return operatorEnrollment{}, err
		}
		if subtle.ConstantTimeCompare(expected, record) != 1 {
			return operatorEnrollment{}, ErrUnauthorized
		}
		factor, err := readOperatorFactor(ctx, tx, account.ID)
		if err != nil {
			return operatorEnrollment{}, err
		}
		if factor.enabled {
			return operatorEnrollment{}, ErrConflict
		}
		if factor.limited(now) {
			return operatorEnrollment{}, errRateLimited
		}
		sealed := mfa.aead.Seal(nil, nil, seed[:], []byte(current.ID))
		expires := now.Add(5 * time.Minute)
		_, err = tx.ExecContext(ctx, `INSERT INTO operator_factors (account_id, seed, challenge_hash, credential_hash, challenge_expires)
			VALUES (?, ?, ?, ?, ?) ON DUPLICATE KEY UPDATE seed = ?, challenge_hash = ?, credential_hash = ?, challenge_expires = ?`,
			current.ID, sealed, challenge[:], credential[:], expires, sealed, challenge[:], credential[:], expires)
		return operatorEnrollment{
			Secret:    base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(seed[:]),
			Challenge: base64.RawURLEncoding.EncodeToString(token[:]), Expires: expires,
		}, err
	})
}

func (s *Store) confirmOperatorEnrollment(ctx context.Context, mfa *OperatorMFA, challenge, code string) (operatorEnrollmentResult, error) {
	if mfa == nil {
		return operatorEnrollmentResult{}, errOperatorMFAUnavailable
	}
	digest, valid := tokenHash(challenge)
	if !valid {
		return operatorEnrollmentResult{}, ErrUnauthorized
	}
	var id string
	if err := s.db.QueryRowContext(ctx, `SELECT account_id FROM operator_factors WHERE challenge_hash = ?`, digest[:]).Scan(&id); err != nil {
		if IsMissing(err) {
			err = ErrUnauthorized
		}
		return operatorEnrollmentResult{}, err
	}
	result, err := InTx(ctx, s, func(tx *sql.Tx) (operatorEnrollmentResult, error) {
		account, record, now, err := lockOperatorAccount(ctx, tx, id)
		if err != nil {
			return operatorEnrollmentResult{}, err
		}
		factor, err := readOperatorFactor(ctx, tx, id)
		if err != nil {
			return operatorEnrollmentResult{}, err
		}
		current := sha256.Sum256(record)
		if factor.enabled || !factor.expires.Valid || !now.Before(factor.expires.Time) ||
			subtle.ConstantTimeCompare(factor.challenge, digest[:]) != 1 ||
			subtle.ConstantTimeCompare(factor.credential, current[:]) != 1 {
			return operatorEnrollmentResult{}, ErrUnauthorized
		}
		if factor.limited(now) {
			return operatorEnrollmentResult{}, errRateLimited
		}
		seed, err := mfa.aead.Open(nil, nil, factor.seed, []byte(id))
		if err != nil {
			return operatorEnrollmentResult{}, errOperatorMFAUnavailable
		}
		counter, ok := acceptedCounter(seed, strings.TrimSpace(code), now, -1)
		if !ok {
			return operatorEnrollmentResult{denied: true}, factor.failure(ctx, tx, id, now)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE operator_factors SET enabled = TRUE, last_counter = ?,
			challenge_hash = NULL, credential_hash = NULL, challenge_expires = NULL, failed_attempts = 0, attempt_until = NULL
			WHERE account_id = ?`, counter, id); err != nil {
			return operatorEnrollmentResult{}, err
		}
		var codes []string
		for range 8 {
			var random [16]byte
			rand.Read(random[:])
			code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(random[:])
			hash := sha256.Sum256([]byte(code))
			if _, err := tx.ExecContext(ctx, `INSERT INTO operator_recovery_codes (account_id, code_hash) VALUES (?, ?)`,
				id, hash[:]); err != nil {
				return operatorEnrollmentResult{}, err
			}
			codes = append(codes, code)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = UTC_TIMESTAMP(6)
			WHERE account_id = ? AND scope = 'operator' AND revoked_at IS NULL`, id); err != nil {
			return operatorEnrollmentResult{}, err
		}
		session, err := issueOperatorSession(ctx, tx, account)
		return operatorEnrollmentResult{Session: session, RecoveryCodes: codes}, err
	})
	if result.denied && err == nil {
		err = ErrUnauthorized
	}
	return result, err
}

func (a *API) registerOperatorMFARoutes() {
	a.registerOperatorFactorManagement()
	a.handle("POST /v1/admin/mfa/enrollment", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		enrollment, err := a.store.beginOperatorEnrollment(r.Context(), a.operatorMFA, input.Email, input.Password)
		return Respond(w, enrollment, err)
	}))
	a.handle("POST /v1/admin/mfa/enrollment/confirm", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		var input struct {
			Challenge string `json:"challenge"`
			Code      string `json:"code"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		result, err := a.store.confirmOperatorEnrollment(r.Context(), a.operatorMFA, input.Challenge, input.Code)
		return Respond(w, result, err)
	}))
}
