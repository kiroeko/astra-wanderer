package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"
	"unicode/utf8"
)

const (
	maxSaveSlots     = 64
	maxSaveSlotBytes = 16 * 1024
	maxSaveSlotInput = 32 * 1024
	maxSaveSlotDepth = 60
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

func validSaveSlotNumber(slot int) bool { return slot >= 0 && slot < maxSaveSlots }

func parseSaveSlot(value string) (int, error) {
	slot, err := strconv.Atoi(value)
	if err != nil || !validSaveSlotNumber(slot) || strconv.Itoa(slot) != value {
		return 0, ErrInvalid
	}
	return slot, nil
}

func validSaveSlotValue(value json.RawMessage) bool {
	_, err := compactSaveSlot(value)
	return err == nil
}

func compactSaveSlot(value json.RawMessage) (string, error) {
	if len(value) > maxSaveSlotInput || !utf8.Valid(value) {
		return "", ErrInvalid
	}
	var compact bytes.Buffer
	if json.Compact(&compact, value) != nil || compact.Len() > maxSaveSlotBytes || !validJSONDepth(compact.Bytes(), maxSaveSlotDepth) {
		return "", ErrInvalid
	}
	return compact.String(), nil
}

// The input is already valid JSON. Count containers outside strings so API
// envelopes also fit within the SDK's JSON decoder limit.
func validJSONDepth(encoded []byte, maximum int) bool {
	depth := 0
	inString := false
	for index := 0; index < len(encoded); index++ {
		if inString {
			switch encoded[index] {
			case '\\':
				index++
			case '"':
				inString = false
			}
			continue
		}
		switch encoded[index] {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > maximum {
				return false
			}
		case '}', ']':
			depth--
		}
	}
	return true
}

// ListSaveSlots returns only metadata for an active account. The left join
// distinguishes an empty directory from a missing or deleting account.
func (s *Store) ListSaveSlots(ctx context.Context, owner string) ([]SaveSlotMetadata, error) {
	if !ValidKey(owner, 64) {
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

func (s *Store) ReadSaveSlot(ctx context.Context, owner string, slot int) (SaveSlot, error) {
	if !ValidKey(owner, 64) || !validSaveSlotNumber(slot) {
		return SaveSlot{}, ErrInvalid
	}
	return scanSaveSlot(s.db.QueryRowContext(ctx, `SELECT s.slot, s.revision, s.updated_at, s.value_data
		FROM account_save_slots s JOIN accounts a ON a.id = s.owner_id
		WHERE s.owner_id = $1 AND s.slot = $2 AND a.deletion_requested_at IS NULL`, owner, slot))
}

// PutSaveSlot creates an unused slot with an empty revision, or replaces a
// slot when its current revision matches. Every success issues a fresh token.
func (s *Store) PutSaveSlot(ctx context.Context, owner string, slot int, revision string, value json.RawMessage) (SaveSlot, error) {
	if !ValidKey(owner, 64) || !validSaveSlotNumber(slot) ||
		(revision != "" && !validObjectRevision(revision)) {
		return SaveSlot{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (SaveSlot, error) {
		if err := lockAccounts(ctx, tx, owner); err != nil {
			return SaveSlot{}, err
		}
		return putSaveSlot(ctx, tx, owner, slot, revision, value)
	})
}

// The caller holds the active account lock and has validated the slot and revision.
func putSaveSlot(ctx context.Context, tx *sql.Tx, owner string, slot int, revision string, value json.RawMessage) (SaveSlot, error) {
	encoded, err := compactSaveSlot(value)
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
	case SQLState(err) == "22P05", SQLState(err) == "22003":
		return SaveSlot{}, ErrInvalid
	default:
		return saved, DuplicateRecord(err)
	}
}

func (s *Store) DeleteSaveSlot(ctx context.Context, owner string, slot int, revision string) error {
	if !ValidKey(owner, 64) || !validSaveSlotNumber(slot) || !validObjectRevision(revision) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, owner); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, deleteSaveSlot(ctx, tx, owner, slot, revision)
	})
	return err
}

// The caller holds the active account lock and has validated the input.
func deleteSaveSlot(ctx context.Context, tx *sql.Tx, owner string, slot int, revision string) error {
	result, err := tx.ExecContext(ctx, `DELETE FROM account_save_slots WHERE owner_id = $1 AND slot = $2 AND revision = $3`,
		owner, slot, revision)
	return ChangedSave(result, err)
}

func scanSaveSlot(row rowScanner) (SaveSlot, error) {
	var saved SaveSlot
	var value []byte
	if err := row.Scan(&saved.Slot, &saved.Revision, &saved.UpdatedAt, &value); err != nil {
		if IsMissing(err) {
			return SaveSlot{}, ErrNotFound
		}
		return SaveSlot{}, err
	}
	saved.Value = value
	return saved, nil
}
