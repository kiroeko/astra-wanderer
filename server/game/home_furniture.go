package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/home"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (s *Service) registerHomeFurniture(routes RoomRoutes) {
	routes.ProtectRoom("POST /v1/rooms/{room}/home-furniture", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input home.Edit
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		result, err := s.changeHomeFurniture(r.Context(), r.PathValue("room"), user, r.Header.Get("Idempotency-Key"), input)
		return httpjson.OK(w, result, err)
	})
}

func (s *Service) changeHomeFurniture(ctx context.Context, room string, caller identity.Identity, key string,
	input home.Edit) (home.Receipt, error) {
	if !keys.Valid(room, 64) || !keys.Valid(key, 96) || !input.Valid() {
		return home.Receipt{}, postgres.ErrInvalid
	}
	if s.PersonalWorld == nil {
		return home.Receipt{}, postgres.ErrNotFound
	}
	var result home.Receipt
	err := s.PersonalWorld.UpdatePersonalMemberWorld(ctx, room, caller, input.Character,
		func(tx *sql.Tx, world worlds.Snapshot, member RoomObservation, access worlds.MemberAccess) (json.RawMessage, error) {
			layout := s.layouts[member.Mode]
			if layout == nil || !layout.Home {
				return nil, postgres.ErrNotFound
			}
			var err error
			result, err = home.ApplyEditTx(ctx, tx, world, layout, member.Actor, member.HasActor, access, key, input)
			return nil, err
		})
	if err != nil {
		return home.Receipt{}, err
	}
	return result, nil
}

func (s *Service) readHomeDecorations(ctx context.Context, place lootLocation, profile characters.Profile) (*home.Decorations, error) {
	return home.ReadDecorations(ctx, s.Store.DB(), place.worldID, s.layouts[place.mapKey], place.member.Actor, profile)
}
