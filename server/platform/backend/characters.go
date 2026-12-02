package backend

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

const maxCharactersPerAccount = characters.MaxPerAccount

type CharacterSave = characters.Save

type Character struct {
	characters.Profile
	roomAccess *admission.AccessRef
	matchBatch string          // set only while allocating a confirmed match
	prepared   json.RawMessage // trusted data prepared by the activity opener
}

type rowScanner interface{ Scan(...any) error }

func characterResult(profile characters.Profile, err error) (Character, error) {
	return Character{Profile: profile}, err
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
		return nil, err
	}
	result := make([]Character, len(profiles))
	for i, profile := range profiles {
		result[i] = Character{Profile: profile}
	}
	return result, err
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

func (s *Store) SaveCharacter(ctx context.Context, account, id string, revision uint64, save json.RawMessage) error {
	return characters.SaveAtRevision(ctx, s.db, account, id, revision, save)
}

func (s *Store) saveCharacterAtHostedSeat(ctx context.Context, room, host, incarnation string, character Character, save json.RawMessage) error {
	return characters.SaveAtHostedSeat(ctx, s.db, room, host, incarnation, character.Profile, save)
}

func ChangedSave(result sql.Result, err error) error {
	return postgres.ChangedRevision(result, err)
}

func validSave(data json.RawMessage) bool { return characters.ValidSave(data) }

func EncodeSave(data json.RawMessage) ([]byte, error) {
	return characters.EncodeSave(data)
}

func ValidKey(key string, maximum int) bool { return keys.Valid(key, maximum) }
