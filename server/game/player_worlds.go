package game

import (
	"context"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (s *Service) landings() scene.Maps { return scene.Maps(s.layouts) }

func (s *Service) RecoverPersonalLanding(ctx context.Context, world, owner, account string) (string, *worlds.PersonalPosition, error) {
	landing, err := s.landings().PersonalSafeLanding(ctx, s.Store.DB(), world, owner, account)
	if postgres.IsMissing(err) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	return landing.Mode, &landing.Position, nil
}

func (s *Service) registerMainWorlds(routes PlayerRoutes) {
	routes.Protect("GET /v1/player-save/worlds", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		items, err := scene.ListMainWorlds(r.Context(), s.Store.DB(), user.ID)
		return httpjson.OK(w, items, err)
	})
	routes.Protect("POST /v1/player-save/worlds/{world}/enter", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			Character string `json:"character_id"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) || !keys.Valid(r.PathValue("world"), 64) {
			return httpjson.ErrInvalid
		}
		if s.OpenOwnedWorld == nil {
			return postgres.ErrNotFound
		}
		world, err := scene.ReadMainWorld(r.Context(), s.Store.DB(), user.ID, r.PathValue("world"))
		if postgres.IsMissing(err) {
			return postgres.ErrNotFound
		}
		if err != nil {
			return err
		}
		owned, err := characters.ReadOwned(r.Context(), s.Store.DB(), user.ID, input.Character)
		if err != nil {
			return err
		}
		principal, err := s.formationPrincipal(r.Context(), user.ID, owned.ID, world.Mode, true)
		if err != nil {
			return err
		}
		grant, err := s.OpenOwnedWorld(r.Context(), user, principal, world.Mode)
		return httpjson.OK(w, grant, err)
	})
}
