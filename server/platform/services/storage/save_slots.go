package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/jsondoc"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const (
	maxSaveSlots     = 64
	MaxSaveSlotBytes = 16 * 1024
	maxSaveSlotInput = 32 * 1024
	MaxSaveSlotDepth = 60
)

type SaveSlotMetadata struct {
	Slot      int       `json:"slot"`
	Revision  string    `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

type SaveSlot struct {
	SaveSlotMetadata
	Value json.RawMessage `json:"value"`
}

func ValidSaveSlotNumber(slot int) bool { return slot >= 0 && slot < maxSaveSlots }

func CompactSaveSlot(value json.RawMessage) (string, error) {
	if len(value) > maxSaveSlotInput || !utf8.Valid(value) {
		return "", ErrInvalid
	}
	var compact bytes.Buffer
	if json.Compact(&compact, value) != nil || compact.Len() > MaxSaveSlotBytes || !jsondoc.ValidDepth(compact.Bytes(), MaxSaveSlotDepth) {
		return "", ErrInvalid
	}
	return compact.String(), nil
}

// ListSaveSlots returns only metadata for an active account. The left join
// distinguishes an empty directory from a missing or deleting account.
func (s Repository) ListSaveSlots(ctx context.Context, owner string) ([]SaveSlotMetadata, error) {
	if !keys.Valid(owner, 64) {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT s.slot, s.revision, s.updated_at
		FROM accounts a LEFT JOIN account_save_slots s ON s.owner_id = a.id
		WHERE a.id = $1 AND a.deletion_requested_at IS NULL ORDER BY s.slot`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	slots := make([]SaveSlotMetadata, 0)
	found := false
	for rows.Next() {
		found = true
		var number sql.NullInt64
		var revision sql.NullString
		var updated sql.NullTime
		if err := rows.Scan(&number, &revision, &updated); err != nil {
			return nil, err
		}
		if number.Valid {
			slots = append(slots, SaveSlotMetadata{Slot: int(number.Int64), Revision: revision.String, UpdatedAt: updated.Time})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	return slots, nil
}

func (s Repository) ReadSaveSlot(ctx context.Context, owner string, slot int) (SaveSlot, error) {
	if !keys.Valid(owner, 64) || !ValidSaveSlotNumber(slot) {
		return SaveSlot{}, ErrInvalid
	}
	return scanSaveSlot(s.db.QueryRowContext(ctx, `SELECT s.slot, s.revision, s.updated_at, s.value_data
		FROM account_save_slots s JOIN accounts a ON a.id = s.owner_id
		WHERE s.owner_id = $1 AND s.slot = $2 AND a.deletion_requested_at IS NULL`, owner, slot))
}

// PutSaveSlot creates an unused slot with an empty revision, or replaces a
// slot when its current revision matches. Every success issues a fresh token.
func (s Repository) PutSaveSlot(ctx context.Context, owner string, slot int, revision string, value json.RawMessage) (SaveSlot, error) {
	if !keys.Valid(owner, 64) || !ValidSaveSlotNumber(slot) ||
		(revision != "" && !ValidRevision(revision)) {
		return SaveSlot{}, ErrInvalid
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (SaveSlot, error) {
		writer, err := LockSaveSlotsTx(ctx, tx, owner)
		if err != nil {
			return SaveSlot{}, err
		}
		return writer.Put(ctx, slot, revision, value)
	})
}

// SaveSlotWriter binds save-slot writes to a locked active account.
type SaveSlotWriter struct {
	tx    *sql.Tx
	owner string
}

func LockSaveSlotsTx(ctx context.Context, tx *sql.Tx, owner string) (SaveSlotWriter, error) {
	if tx == nil || !keys.Valid(owner, 64) {
		return SaveSlotWriter{}, ErrInvalid
	}
	if err := lockAccounts(ctx, tx, owner); err != nil {
		return SaveSlotWriter{}, err
	}
	return SaveSlotWriter{tx, owner}, nil
}

func (w SaveSlotWriter) Put(ctx context.Context, slot int, revision string, value json.RawMessage) (SaveSlot, error) {
	if w.tx == nil || !ValidSaveSlotNumber(slot) || revision != "" && !ValidRevision(revision) {
		return SaveSlot{}, ErrInvalid
	}
	return putSaveSlot(ctx, w.tx, w.owner, slot, revision, value)
}

func putSaveSlot(ctx context.Context, tx *sql.Tx, owner string, slot int, revision string, value json.RawMessage) (SaveSlot, error) {
	encoded, err := CompactSaveSlot(value)
	if err != nil {
		return SaveSlot{}, err
	}
	next := rand.Text()
	var row *sql.Row
	if revision == "" {
		row = tx.QueryRowContext(ctx, `INSERT INTO account_save_slots
			(owner_id, slot, revision, value_data) VALUES ($1, $2, $3, $4::json)
			RETURNING slot, revision, updated_at, value_data`, owner, slot, next, encoded)
	} else {
		row = tx.QueryRowContext(ctx, `UPDATE account_save_slots SET revision = $3, value_data = $4::json,
			updated_at = statement_timestamp() WHERE owner_id = $1 AND slot = $2 AND revision = $5
			RETURNING slot, revision, updated_at, value_data`, owner, slot, next, encoded, revision)
	}
	saved, err := scanSaveSlot(row)
	switch {
	case err == ErrNotFound:
		return SaveSlot{}, ErrConflict
	case postgres.SQLState(err) == "22P05", postgres.SQLState(err) == "22003":
		return SaveSlot{}, ErrInvalid
	default:
		return saved, postgres.DuplicateRecord(err)
	}
}

func (s Repository) DeleteSaveSlot(ctx context.Context, owner string, slot int, revision string) error {
	if !keys.Valid(owner, 64) || !ValidSaveSlotNumber(slot) || !ValidRevision(revision) {
		return ErrInvalid
	}
	_, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		writer, err := LockSaveSlotsTx(ctx, tx, owner)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writer.Delete(ctx, slot, revision)
	})
	return err
}

func (w SaveSlotWriter) Delete(ctx context.Context, slot int, revision string) error {
	if w.tx == nil || !ValidSaveSlotNumber(slot) || !ValidRevision(revision) {
		return ErrInvalid
	}
	result, err := w.tx.ExecContext(ctx, `DELETE FROM account_save_slots WHERE owner_id = $1 AND slot = $2 AND revision = $3`,
		w.owner, slot, revision)
	return postgres.ChangedRevision(result, err)
}

type SaveSlotSnapshot struct {
	Slot  int
	Value json.RawMessage
}

// Restore replaces only the slots owned by the account locked by this writer.
func (w SaveSlotWriter) Restore(ctx context.Context, slots []SaveSlotSnapshot) error {
	if w.tx == nil || len(slots) > maxSaveSlots {
		return ErrInvalid
	}
	seen := make(map[int]bool, len(slots))
	for _, slot := range slots {
		if !ValidSaveSlotNumber(slot.Slot) || seen[slot.Slot] {
			return ErrInvalid
		}
		if _, err := CompactSaveSlot(slot.Value); err != nil {
			return err
		}
		seen[slot.Slot] = true
	}
	if _, err := w.tx.ExecContext(ctx, `DELETE FROM account_save_slots WHERE owner_id = $1`, w.owner); err != nil {
		return err
	}
	for _, slot := range slots {
		if _, err := putSaveSlot(ctx, w.tx, w.owner, slot.Slot, "", slot.Value); err != nil {
			return err
		}
	}
	return nil
}

func scanSaveSlot(row rowScanner) (SaveSlot, error) {
	var saved SaveSlot
	var value []byte
	if err := row.Scan(&saved.Slot, &saved.Revision, &saved.UpdatedAt, &value); err != nil {
		if postgres.IsMissing(err) {
			return SaveSlot{}, ErrNotFound
		}
		return SaveSlot{}, err
	}
	saved.Value = value
	return saved, nil
}
