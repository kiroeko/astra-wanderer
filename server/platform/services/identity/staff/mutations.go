package staff

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

// RecordChange commits an authorized operator change, its receipt and audit.
func RecordChange[T any](ctx context.Context, db *sql.DB, actor identity.Identity, permission, requestKey, action, target, reason string,
	input any, change func(*sql.Tx) (T, error)) (T, error) {
	return RecordChangeWithFingerprint(ctx, db, actor, permission, requestKey, action, target, reason,
		input, nil, nil, change)
}

// RecordChangeWithFingerprint also accepts a private input fingerprint and
// transaction-scoped checks that must run even when returning a saved receipt.
func RecordChangeWithFingerprint[T any](ctx context.Context, db *sql.DB, actor identity.Identity, permission, requestKey, action, target, reason string,
	input any, fingerprint []byte, auditTarget func(T) string, change func(*sql.Tx) (T, error), guards ...func(*sql.Tx) error) (T, error) {
	var empty T
	reason = strings.TrimSpace(reason)
	if !keys.Valid(requestKey, 96) || !ValidReason(reason) {
		return empty, ErrInvalid
	}
	payload, err := json.Marshal(struct {
		Action string
		Target string
		Reason string
		Change any
	}{action, target, reason, input})
	if err != nil {
		return empty, err
	}
	// Bind private request fields without writing them to the audit.
	hash := sha256.Sum256(append(payload, fingerprint...))
	return changeInTx(ctx, db, func(tx *sql.Tx) (T, error) {
		if err := RequireTx(ctx, tx, actor, permission); err != nil {
			return empty, err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO operator_mutation_receipts (actor_id, request_key, payload_hash)
			VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, actor.ID, requestKey, hash[:])
		if err != nil {
			return empty, err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return empty, err
		}
		// Lock the receipt first. Entry points can then revalidate access
		// before either applying a change or returning a stored response.
		for _, guard := range guards {
			if err := guard(tx); err != nil {
				return empty, err
			}
		}
		if inserted == 0 {
			var priorHash, response []byte
			if err := tx.QueryRowContext(ctx, `SELECT payload_hash, response_data FROM operator_mutation_receipts
				WHERE actor_id = $1 AND request_key = $2`, actor.ID, requestKey).Scan(&priorHash, &response); err != nil {
				return empty, err
			}
			if !bytes.Equal(hash[:], priorHash) {
				return empty, ErrConflict
			}
			var previous T
			err := json.Unmarshal(response, &previous)
			return previous, err
		}
		updated, err := change(tx)
		if err != nil {
			return empty, err
		}
		auditedTarget := target
		if auditTarget != nil {
			auditedTarget = auditTarget(updated)
		}
		if err := WriteCompletedAuditTx(ctx, tx, actor.ID, action, auditedTarget, struct {
			Reason     string `json:"reason"`
			RequestKey string `json:"request_key"`
			Change     any    `json:"change"`
		}{reason, requestKey, input}); err != nil {
			return empty, err
		}
		response, err := json.Marshal(updated)
		if err != nil {
			return empty, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE operator_mutation_receipts SET response_data = $3
			WHERE actor_id = $1 AND request_key = $2`, actor.ID, requestKey, response)
		return updated, err
	})
}

func ValidReason(reason string) bool {
	return reason != "" && utf8.ValidString(reason) &&
		utf8.RuneCountInString(reason) <= 160 && !strings.ContainsRune(reason, '\x00')
}

func WriteCompletedAuditTx(ctx context.Context, tx *sql.Tx, actor, action, target string, details any) error {
	data, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, details, outcome, completed_at)
		VALUES ($1, $2, $3, $4, 'success', statement_timestamp())`, actor, action, target, data)
	return err
}

func changeInTx[T any](ctx context.Context, db *sql.DB, work func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	value, err := work(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return value, nil
}
