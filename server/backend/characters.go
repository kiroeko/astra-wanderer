package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"time"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

const maxCharactersPerAccount = 8

type Character struct {
	ID        string          `json:"id"`
	AccountID string          `json:"account_id"`
	Name      string          `json:"name"`
	Template  string          `json:"template"`
	Save      json.RawMessage `json:"save"`
	Version   uint64          `json:"version"`
	UpdatedAt time.Time       `json:"updated_at"`
}

const characterColumns = "id, account_id, name, template_key, save_data, save_version, updated_at"

type rowScanner interface{ Scan(...any) error }

func scanCharacter(row rowScanner) (Character, error) {
	var character Character
	var save []byte
	err := row.Scan(&character.ID, &character.AccountID, &character.Name, &character.Template,
		&save, &character.Version, &character.UpdatedAt)
	if isMissing(err) {
		return Character{}, ErrNotFound
	}
	character.Save = json.RawMessage(save)
	return character, err
}

// CreateCharacter accepts initial data from the registered template on the
// server. Client-supplied values never become the initial character save.
func (s *Store) CreateCharacter(ctx context.Context, accountID, name, template string, initial json.RawMessage) (Character, error) {
	name = strings.TrimSpace(name)
	if !validName(name) || !validKey(template, 64) || !validSave(initial) {
		return Character{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Character{}, err
	}
	defer tx.Rollback()
	var lockedAccount string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = ? FOR UPDATE`, accountID).Scan(&lockedAccount); err != nil {
		if isMissing(err) {
			return Character{}, ErrNotFound
		}
		return Character{}, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM characters WHERE account_id = ?`, accountID).Scan(&count); err != nil {
		return Character{}, err
	}
	if count >= maxCharactersPerAccount {
		return Character{}, ErrConflict
	}
	id := rand.Text()
	_, err = tx.ExecContext(ctx, `INSERT INTO characters (id, account_id, name, template_key, save_data) VALUES (?, ?, ?, ?, ?)`,
		id, accountID, name, template, []byte(initial))
	if err != nil {
		return Character{}, duplicateRecord(err)
	}
	character, err := scanCharacter(tx.QueryRowContext(ctx, `SELECT `+characterColumns+` FROM characters WHERE id = ?`, id))
	if err != nil {
		return Character{}, err
	}
	return character, tx.Commit()
}

func (s *Store) Characters(ctx context.Context, accountID string) ([]Character, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+characterColumns+` FROM characters WHERE account_id = ? ORDER BY created_at, id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	characters := make([]Character, 0, maxCharactersPerAccount)
	for rows.Next() {
		character, err := scanCharacter(rows)
		if err != nil {
			return nil, err
		}
		characters = append(characters, character)
	}
	return characters, rows.Err()
}

func (s *Store) Character(ctx context.Context, accountID, id string) (Character, error) {
	return scanCharacter(s.db.QueryRowContext(ctx, `SELECT `+characterColumns+` FROM characters WHERE account_id = ? AND id = ?`, accountID, id))
}

// SaveCharacter is a trusted world operation. A stale writer loses the version
// check rather than overwriting the newer owner's save.
func (s *Store) SaveCharacter(ctx context.Context, accountID, id string, version uint64, save json.RawMessage) error {
	if version == 0 || !validSave(save) {
		return ErrInvalid
	}
	result, err := s.db.ExecContext(ctx, `UPDATE characters SET save_data = ?, save_version = save_version + 1
		WHERE account_id = ? AND id = ? AND save_version = ?`, []byte(save), accountID, id, version)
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
	return len(save) <= netcode.MaxSeatDataBytes && bytes.HasPrefix(bytes.TrimSpace(save), []byte{'{'}) && json.Valid(save)
}

func validKey(key string, maximum int) bool {
	if key == "" || len(key) > maximum {
		return false
	}
	for _, character := range key {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '_' || character == '-' || character == '.') {
			return false
		}
	}
	return true
}
