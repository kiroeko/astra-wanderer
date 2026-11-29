// Package characters owns character profiles, their saves and restore rules.
package characters

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

const MaxPerAccount = 128
const SaveFormat = 1

var (
	ErrInvalid  = errors.New("invalid character data")
	ErrNotFound = errors.New("character not found")
	ErrConflict = errors.New("character write conflict")
)

type Save struct {
	FormatVersion uint32          `json:"format_version"`
	Data          json.RawMessage `json:"data"`
}

type Profile struct {
	ID        string    `json:"id"`
	AccountID string    `json:"account_id"`
	Name      string    `json:"name"`
	Template  string    `json:"template"`
	Save      Save      `json:"save"`
	Revision  uint64    `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

const profileColumns = "id, account_id, name, template_key, save_data, save_version, updated_at"

type rowScanner interface{ Scan(...any) error }

func scanProfile(row rowScanner) (Profile, error) {
	var character Profile
	var save []byte
	err := row.Scan(&character.ID, &character.AccountID, &character.Name, &character.Template,
		&save, &character.Revision, &character.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	if err := json.Unmarshal(save, &character.Save); err != nil {
		return Profile{}, fmt.Errorf("decode character save: %w", err)
	}
	if character.Save.FormatVersion != SaveFormat || !ValidSave(character.Save.Data) {
		return Profile{}, fmt.Errorf("unsupported or invalid character save format %d", character.Save.FormatVersion)
	}
	return character, nil
}

// Create initializes an owned character from the caller's trusted template.
func Create(ctx context.Context, tx *sql.Tx, accountID, name, template string, initial json.RawMessage) (Profile, error) {
	name = strings.TrimSpace(name)
	if !keys.ValidDisplayName(name) || !keys.Valid(template, 64) {
		return Profile{}, ErrInvalid
	}
	encoded, err := EncodeSave(initial)
	if err != nil {
		return Profile{}, err
	}
	if err := identity.LockAccountForUpdate(ctx, tx, accountID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Profile{}, ErrNotFound
		}
		return Profile{}, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM characters WHERE account_id = $1`, accountID).Scan(&count); err != nil {
		return Profile{}, err
	}
	if count >= MaxPerAccount {
		return Profile{}, ErrConflict
	}
	id := rand.Text()
	character, err := scanProfile(tx.QueryRowContext(ctx, `INSERT INTO characters (id, account_id, name, template_key, save_data)
		VALUES ($1, $2, $3, $4, $5::jsonb) RETURNING `+profileColumns, id, accountID, name, template, string(encoded)))
	if sqlState(err) == "23505" {
		return Profile{}, ErrConflict
	}
	return character, err
}

func List(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, accountID string) ([]Profile, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+profileColumns+` FROM characters WHERE account_id = $1 ORDER BY created_at, id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := make([]Profile, 0, MaxPerAccount)
	for rows.Next() {
		profile, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, profile)
	}
	return profiles, rows.Err()
}

type characterQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readOwnedCharacter(ctx context.Context, query characterQuery, accountID, id, lock string) (Profile, error) {
	return scanProfile(query.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM characters WHERE account_id = $1 AND id = $2`+lock, accountID, id))
}

func Read(ctx context.Context, query characterQuery, id string) (Profile, error) {
	return scanProfile(query.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM characters WHERE id = $1`, id))
}

// ReadOwned reads an owned character using the caller's snapshot.
func ReadOwned(ctx context.Context, query characterQuery, accountID, id string) (Profile, error) {
	return readOwnedCharacter(ctx, query, accountID, id, "")
}

// LockOwned takes the owned character's write lock and reads its state.
func LockOwned(ctx context.Context, tx *sql.Tx, accountID, id string) (Profile, error) {
	return readOwnedCharacter(ctx, tx, accountID, id, " FOR UPDATE")
}

// FirstOfTemplate returns the oldest owned instance of the template.
func FirstOfTemplate(ctx context.Context, tx *sql.Tx, accountID, template string) (Profile, error) {
	return firstCharacterOfTemplate(ctx, tx, accountID, template, "")
}

// LockFirstOfTemplate locks the oldest owned instance of the template.
func LockFirstOfTemplate(ctx context.Context, tx *sql.Tx, accountID, template string) (Profile, error) {
	return firstCharacterOfTemplate(ctx, tx, accountID, template, " FOR UPDATE")
}

func firstCharacterOfTemplate(ctx context.Context, tx *sql.Tx, accountID, template, lock string) (Profile, error) {
	return scanProfile(tx.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM characters
		WHERE account_id = $1 AND template_key = $2 ORDER BY created_at, id LIMIT 1`+lock, accountID, template))
}

const updateCharacterSave = `UPDATE characters SET save_data = $1::jsonb, save_version = save_version + 1`

// SaveLocked updates a character previously locked in tx. Use SaveAtRevision
// for writes that rely on an optimistic revision check.
func SaveLocked(ctx context.Context, tx *sql.Tx, id string, save json.RawMessage) (Profile, error) {
	encoded, err := EncodeSave(save)
	if err != nil {
		return Profile{}, err
	}
	return scanProfile(tx.QueryRowContext(ctx, updateCharacterSave+` WHERE id = $2 RETURNING `+profileColumns, string(encoded), id))
}

// SaveAtRevision is a trusted world operation. A stale writer loses the version
// check rather than overwriting the newer owner's save.
func SaveAtRevision(ctx context.Context, db *sql.DB, accountID, id string, revision uint64, save json.RawMessage) error {
	if revision == 0 {
		return ErrInvalid
	}
	encoded, err := EncodeSave(save)
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, updateCharacterSave+`
		WHERE account_id = $2 AND id = $3 AND save_version = $4`, string(encoded), accountID, id, revision)
	return changedSave(result, err)
}

// SaveAtHostedSeat checks the current seat and host incarnation in
// the same statement as the character revision update.
func SaveAtHostedSeat(ctx context.Context, db *sql.DB, room, host, incarnation string, character Profile, data json.RawMessage) error {
	save, err := EncodeSave(data)
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `WITH live_seat AS (
		SELECT s.character_id FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id
		JOIN room_hosts h ON h.id = r.host_id WHERE s.character_id = $3 AND r.id = $5
		  AND h.id = $6 AND h.incarnation = $7 AND h.lease_until > clock_timestamp()
		FOR SHARE OF s, r, h
	)
	UPDATE characters c SET save_data = $1, save_version = c.save_version + 1 FROM live_seat
	WHERE c.account_id = $2 AND c.id = live_seat.character_id AND c.save_version = $4`,
		save, character.AccountID, character.ID, character.Revision, room, host, incarnation)
	return changedSave(result, err)
}

func changedSave(result sql.Result, err error) error {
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

func ValidSave(save json.RawMessage) bool {
	if len(save) > 4*netcode.MaxSeatDataBytes || !bytes.HasPrefix(bytes.TrimSpace(save), []byte{'{'}) {
		return false
	}
	var compact bytes.Buffer
	return json.Compact(&compact, save) == nil && compact.Len() <= netcode.MaxSeatDataBytes
}

func EncodeSave(data json.RawMessage) ([]byte, error) {
	if !ValidSave(data) {
		return nil, ErrInvalid
	}
	return json.Marshal(Save{FormatVersion: SaveFormat, Data: data})
}

func sqlState(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return ""
}
