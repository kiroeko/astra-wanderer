package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

const maxCharactersPerAccount = 128
const characterSaveFormat = 1

type CharacterSave struct {
	FormatVersion uint32          `json:"format_version"`
	Data          json.RawMessage `json:"data"`
}

type Character struct {
	ID         string        `json:"id"`
	AccountID  string        `json:"account_id"`
	Name       string        `json:"name"`
	Template   string        `json:"template"`
	Save       CharacterSave `json:"save"`
	Revision   uint64        `json:"revision"`
	UpdatedAt  time.Time     `json:"updated_at"`
	roomAccess *admission.AccessRef
}

const CharacterColumns = "id, account_id, name, template_key, save_data, save_version, updated_at"

type rowScanner interface{ Scan(...any) error }

func ScanCharacter(row rowScanner) (Character, error) {
	var character Character
	var save []byte
	err := row.Scan(&character.ID, &character.AccountID, &character.Name, &character.Template,
		&save, &character.Revision, &character.UpdatedAt)
	if IsMissing(err) {
		return Character{}, ErrNotFound
	}
	if err != nil {
		return Character{}, err
	}
	if err := json.Unmarshal(save, &character.Save); err != nil {
		return Character{}, fmt.Errorf("decode character save: %w", err)
	}
	if character.Save.FormatVersion != characterSaveFormat || !validSave(character.Save.Data) {
		return Character{}, fmt.Errorf("unsupported or invalid character save format %d", character.Save.FormatVersion)
	}
	return character, nil
}

// CreateCharacter accepts initial data from the registered template on the
// server. Client-supplied values never become the initial character save.
func (s *Store) CreateCharacter(ctx context.Context, accountID, name, template string, initial json.RawMessage) (Character, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (Character, error) {
		return CreateCharacterInTx(ctx, tx, accountID, name, template, initial)
	})
}

// CreateCharacterInTx lets trusted game operations create an owned character
// in the same transaction as the corresponding acquisition receipt and costs.
func CreateCharacterInTx(ctx context.Context, tx *sql.Tx, accountID, name, template string, initial json.RawMessage) (Character, error) {
	name = strings.TrimSpace(name)
	if !validName(name) || !ValidKey(template, 64) {
		return Character{}, ErrInvalid
	}
	encoded, err := EncodeSave(initial)
	if err != nil {
		return Character{}, err
	}
	var lockedAccount string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL FOR UPDATE`, accountID).Scan(&lockedAccount); err != nil {
		if IsMissing(err) {
			return Character{}, ErrNotFound
		}
		return Character{}, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM characters WHERE account_id = $1`, accountID).Scan(&count); err != nil {
		return Character{}, err
	}
	if count >= maxCharactersPerAccount {
		return Character{}, ErrConflict
	}
	id := rand.Text()
	character, err := ScanCharacter(tx.QueryRowContext(ctx, `INSERT INTO characters (id, account_id, name, template_key, save_data)
		VALUES ($1, $2, $3, $4, $5::jsonb) RETURNING `+CharacterColumns, id, accountID, name, template, string(encoded)))
	if err != nil {
		return Character{}, DuplicateRecord(err)
	}
	return character, nil
}

func (s *Store) Characters(ctx context.Context, accountID string) ([]Character, error) {
	return readCharacters(ctx, s.db, accountID)
}

func readCharacters(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, accountID string) ([]Character, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+CharacterColumns+` FROM characters WHERE account_id = $1 ORDER BY created_at, id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	characters := make([]Character, 0, maxCharactersPerAccount)
	for rows.Next() {
		character, err := ScanCharacter(rows)
		if err != nil {
			return nil, err
		}
		characters = append(characters, character)
	}
	return characters, rows.Err()
}

func (s *Store) Character(ctx context.Context, accountID, id string) (Character, error) {
	return ScanCharacter(s.db.QueryRowContext(ctx, `SELECT `+CharacterColumns+` FROM characters WHERE account_id = $1 AND id = $2`, accountID, id))
}

// SaveCharacter is a trusted world operation. A stale writer loses the version
// check rather than overwriting the newer owner's save.
func (s *Store) SaveCharacter(ctx context.Context, accountID, id string, revision uint64, save json.RawMessage) error {
	if revision == 0 {
		return ErrInvalid
	}
	encoded, err := EncodeSave(save)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE characters SET save_data = $1::jsonb, save_version = save_version + 1
		WHERE account_id = $2 AND id = $3 AND save_version = $4`, string(encoded), accountID, id, revision)
	return ChangedSave(result, err)
}

func ChangedSave(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return ErrConflict
	}
	return nil
}

func validSave(save json.RawMessage) bool {
	if len(save) > 4*netcode.MaxSeatDataBytes || !bytes.HasPrefix(bytes.TrimSpace(save), []byte{'{'}) {
		return false
	}
	var compact bytes.Buffer
	return json.Compact(&compact, save) == nil && compact.Len() <= netcode.MaxSeatDataBytes
}

func EncodeSave(data json.RawMessage) ([]byte, error) {
	if !validSave(data) {
		return nil, ErrInvalid
	}
	return json.Marshal(CharacterSave{FormatVersion: characterSaveFormat, Data: data})
}

func ValidKey(key string, maximum int) bool { return keys.Valid(key, maximum) }
