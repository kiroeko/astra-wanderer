package backend

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

const maxCharactersPerAccount = characters.MaxPerAccount

type CharacterSave = characters.Save

type Character struct {
	characters.Profile
	roomAccess *admission.AccessRef
}

type rowScanner interface{ Scan(...any) error }

func characterError(err error) error {
	switch err {
	case characters.ErrInvalid:
		return ErrInvalid
	case characters.ErrNotFound:
		return ErrNotFound
	case characters.ErrConflict:
		return ErrConflict
	}
	return err
}

func characterResult(profile characters.Profile, err error) (Character, error) {
	return Character{Profile: profile}, characterError(err)
}

// CreateCharacter accepts the initial data from the registered server template.
func (s *Store) CreateCharacter(ctx context.Context, account, name, template string, initial json.RawMessage) (Character, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (Character, error) {
		return CreateCharacterInTx(ctx, tx, account, name, template, initial)
	})
}

// CreateCharacterInTx lets game operations share the acquisition transaction.
func CreateCharacterInTx(ctx context.Context, tx *sql.Tx, account, name, template string, initial json.RawMessage) (Character, error) {
	return characterResult(characters.Create(ctx, tx, account, name, template, initial))
}

func (s *Store) Characters(ctx context.Context, account string) ([]Character, error) {
	return readCharacters(ctx, s.db, account)
}

func readCharacters(ctx context.Context, query interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, account string) ([]Character, error) {
	profiles, err := characters.List(ctx, query, account)
	if profiles == nil {
		return nil, characterError(err)
	}
	result := make([]Character, len(profiles))
	for i, profile := range profiles {
		result[i] = Character{Profile: profile}
	}
	return result, characterError(err)
}

func (s *Store) Character(ctx context.Context, account, id string) (Character, error) {
	return characterResult(characters.ReadOwned(ctx, s.db, account, id))
}

func readCharacterByIDInTx(ctx context.Context, tx *sql.Tx, id string) (Character, error) {
	return characterResult(characters.Read(ctx, tx, id))
}

func ReadCharacterInTx(ctx context.Context, tx *sql.Tx, account, id string) (Character, error) {
	return characterResult(characters.ReadOwned(ctx, tx, account, id))
}

func LockCharacterInTx(ctx context.Context, tx *sql.Tx, account, id string) (Character, error) {
	return characterResult(characters.LockOwned(ctx, tx, account, id))
}

func FirstCharacterOfTemplateInTx(ctx context.Context, tx *sql.Tx, account, template string) (Character, error) {
	return characterResult(characters.FirstOfTemplate(ctx, tx, account, template))
}

func LockFirstCharacterOfTemplateInTx(ctx context.Context, tx *sql.Tx, account, template string) (Character, error) {
	return characterResult(characters.LockFirstOfTemplate(ctx, tx, account, template))
}

func SaveLockedCharacterInTx(ctx context.Context, tx *sql.Tx, character Character, save json.RawMessage) (Character, error) {
	return characterResult(characters.SaveLocked(ctx, tx, character.ID, save))
}

func (s *Store) SaveCharacter(ctx context.Context, account, id string, revision uint64, save json.RawMessage) error {
	return characterError(characters.SaveAtRevision(ctx, s.db, account, id, revision, save))
}

func (s *Store) saveCharacterAtHostedSeat(ctx context.Context, room, host, incarnation string, character Character, save json.RawMessage) error {
	return characterError(characters.SaveAtHostedSeat(ctx, s.db, room, host, incarnation, character.Profile, save))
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

func validSave(data json.RawMessage) bool { return characters.ValidSave(data) }

func EncodeSave(data json.RawMessage) ([]byte, error) {
	encoded, err := characters.EncodeSave(data)
	return encoded, characterError(err)
}

func ValidKey(key string, maximum int) bool { return keys.Valid(key, maximum) }
