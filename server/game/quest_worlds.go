package game

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (s *Service) enterQuestWorld(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	quest, found := s.quests.find(r.PathValue("quest"))
	if !found || quest.RoomVariant == "" {
		return postgres.ErrNotFound
	}
	var input struct {
		Character string `json:"character_id"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
		return httpjson.ErrInvalid
	}
	ctx := r.Context()
	if _, err := characters.ReadOwned(ctx, s.Store.DB(), user.ID, input.Character); err != nil {
		if postgres.IsMissing(err) {
			return postgres.ErrNotFound
		}
		return err
	}
	enter := s.OpenActivityRoom
	if s.worldPolicies[quest.RoomVariant].RecordChanges {
		enter = s.OpenOwnedWorld
	}
	if enter == nil {
		return postgres.ErrNotFound
	}
	if _, err := s.prepareQuestVariant(ctx, user.ID, quest.Key, false); err != nil {
		return err
	}
	principal, err := s.formationPrincipal(ctx, user.ID, input.Character, quest.RoomVariant, s.worldPolicies[quest.RoomVariant].RecordChanges)
	if err != nil {
		return err
	}
	grant, err := enter(ctx, user, principal, quest.RoomVariant)
	return httpjson.OK(w, grant, err)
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
