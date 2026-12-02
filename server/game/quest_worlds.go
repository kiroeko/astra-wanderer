package game

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (s *Service) enterQuestWorld(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	quest, found := s.quests.find(r.PathValue("quest"))
	if !found || quest.RoomVariant == "" {
		return postgres.ErrNotFound
	}
	var input struct {
		Character string `json:"character_id"`
		Attempt   int64  `json:"attempt"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) || input.Attempt <= 0 {
		return httpjson.ErrInvalid
	}
	ctx := r.Context()
	if _, err := characters.ReadOwned(ctx, s.Store.DB(), user.ID, input.Character); err != nil {
		if postgres.IsMissing(err) {
			return postgres.ErrNotFound
		}
		return err
	}
	grant, err := s.openQuestWorld(ctx, user, input.Character, quest.Key, quest.RoomVariant, input.Attempt)
	return httpjson.OK(w, grant, err)
}

func (s *Service) openQuestWorld(ctx context.Context, user identity.Identity, character, key, mode string, attempt int64) (admission.Grant, error) {
	recorded := s.worldPolicies[mode].RecordChanges
	enter := s.openUnlistedActivity
	if recorded {
		enter = s.OpenOwnedWorld
	}
	if enter == nil || !recorded && s.OpenActivityRoom == nil {
		return admission.Grant{}, postgres.ErrNotFound
	}
	cursors, err := s.prepareQuestVariant(ctx, user.ID, key, attempt, false)
	if err != nil {
		return admission.Grant{}, err
	}
	principal, err := s.formationPrincipal(ctx, user.ID, character, mode, recorded)
	if err != nil {
		return admission.Grant{}, err
	}
	previous := cursors[key].RetryRoom
	if previous != "" && s.CloseQuestRoom != nil {
		// The retired world is already fenced. Let its host release the seat before reserving the retry.
		if err := s.CloseQuestRoom(ctx, previous, user.ID); err != nil &&
			!errors.Is(err, postgres.ErrNotFound) && !errors.Is(err, netcode.ErrRoomClosed) {
			return admission.Grant{}, err
		}
	}
	grant, err := enter(ctx, user, principal, mode)
	if previous == "" || !errors.Is(err, postgres.ErrConflict) {
		return grant, err
	}
	// On a matchmaker the previous room closes on its own host.
	timeout, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	retry := time.NewTicker(75 * time.Millisecond)
	defer retry.Stop()
	for errors.Is(err, postgres.ErrConflict) {
		select {
		case <-timeout.Done():
			if ctx.Err() != nil {
				return admission.Grant{}, ctx.Err()
			}
			return admission.Grant{}, errQuestRoomClosing
		case <-retry.C:
			grant, err = enter(timeout, user, principal, mode)
		}
	}
	return grant, err
}

func createQuestWorld(ctx context.Context, tx *sql.Tx, account string, quest QuestDefinition, cursor *questCursor) error {
	if cursor.WorldID != "" {
		return nil
	}
	world, err := worlds.CreateTemporaryTx(ctx, tx, account, quest.RoomVariant, []byte("{}"))
	if err != nil {
		return worlds.StateError(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE player_quests SET world_id=$3 WHERE account_id=$1 AND quest_key=$2`, account, quest.Key, world.ID); err != nil {
		return err
	}
	cursor.WorldID = world.ID
	return nil
}

func retireQuestWorld(ctx context.Context, tx *sql.Tx, account string, cursor questCursor) error {
	if cursor.WorldID == "" {
		return nil
	}
	if err := worlds.RetireTemporaryTx(ctx, tx, account, cursor.WorldID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_quests SET world_id=NULL WHERE account_id=$1 AND quest_key=$2`, account, cursor.Key)
	return err
}
