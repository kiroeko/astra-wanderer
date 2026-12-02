package game

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (s *Service) interactDungeon(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Character string `json:"character_id"`
		Objective string `json:"objective"`
		Active    *bool  `json:"active,omitempty"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) || !keys.Valid(input.Objective, 48) {
		return postgres.ErrInvalid
	}
	if s.SignalRoom == nil || s.Exploration == nil {
		return postgres.ErrNotFound
	}
	ctx, room := r.Context(), r.PathValue("room")
	err := s.Exploration.WithMember(room, user, input.Character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		activity, found := s.activity(member.Mode)
		if !found || activity.Dungeon == nil || len(activity.Dungeon.Interactions)+len(activity.Dungeon.Mechanisms) == 0 || !member.HasActor {
			return postgres.ErrNotFound
		}
		_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			_, err := seat.LockCharacter(ctx, tx)
			return struct{}{}, err
		})
		if err != nil {
			return err
		}
		raw, err := json.Marshal(combat.DungeonInteraction{Seat: member.Actor.ControlledBy, Key: input.Objective, Active: input.Active})
		if err != nil {
			return err
		}
		_, err = s.SignalRoom(ctx, room, combat.DungeonInteractSignal, raw)
		if errors.Is(err, netcode.ErrSignalRejected) {
			return postgres.ErrConflict
		}
		return err
	})
	return httpjson.OK(w, map[string]bool{"applied": true}, err)
}
