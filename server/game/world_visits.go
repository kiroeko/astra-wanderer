package game

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func (s *Service) registerWorldVisits(routes PlayerRoutes) {
	const base = "/v1/player-save/world-visits"
	routes.Protect("GET "+base, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		requests, err := admission.VisitRequests(r.Context(), s.Store.DB(), user.ID)
		return httpjson.OK(w, requests, err)
	})
	routes.Protect("POST "+base+"/{owner}", s.requestPlayerWorld)
	routes.Protect("POST "+base+"/{owner}/enter", s.enterPlayerWorld)
	routes.Protect("POST "+base+"/{owner}/maps/{map}", s.requestPlayerWorld)
	routes.Protect("POST "+base+"/{owner}/maps/{map}/enter", s.enterPlayerWorld)
}

func (s *Service) requestPlayerWorld(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	owner, mapKey, ctx := r.PathValue("owner"), r.PathValue("map"), r.Context()
	if !keys.Valid(owner, 64) || owner == user.ID || r.URL.RawQuery != "" {
		return postgres.ErrInvalid
	}
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		world, _, err := s.visitDestination(ctx, tx, owner, user.ID, mapKey)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, admission.RequestVisitTx(ctx, tx, world, user.ID, mapKey)
	})
	if postgres.IsMissing(err) {
		err = postgres.ErrNotFound
	}
	return httpjson.NoContent(w, err)
}

func (s *Service) enterPlayerWorld(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	owner, mapKey, ctx := r.PathValue("owner"), r.PathValue("map"), r.Context()
	if !keys.Valid(owner, 64) || mapKey != "" && !keys.Valid(mapKey, 64) || mapKey == "" && owner == user.ID || r.URL.RawQuery != "" {
		return postgres.ErrInvalid
	}
	if s.VisitSavedWorld == nil {
		return postgres.ErrNotFound
	}
	db := s.Store.DB()
	if mapKey == "" {
		friend, err := relationships.IsFriend(ctx, db, user.ID, owner)
		if err != nil {
			return err
		}
		if !friend {
			return identity.ErrForbidden
		}
	}
	world, character, err := s.visitDestination(ctx, db, owner, user.ID, mapKey)
	if postgres.IsMissing(err) {
		return postgres.ErrNotFound
	}
	if err != nil {
		return err
	}
	grant, err := s.VisitSavedWorld(ctx, user, character, world, mapKey)
	return httpjson.OK(w, grant, err)
}

func (s *Service) visitDestination(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, owner, account, mapKey string) (string, string, error) {
	var world, character string
	if mapKey == "" {
		err := q.QueryRowContext(ctx, `SELECT host.world_id,guest.protagonist_id
			FROM player_saves host JOIN player_saves guest ON guest.account_id=$2 WHERE host.account_id=$1`,
			owner, account).Scan(&world, &character)
		return world, character, err
	}
	layout := s.layouts[mapKey]
	if layout == nil || !layout.Home {
		return "", "", postgres.ErrNotFound
	}
	err := q.QueryRowContext(ctx, `SELECT p.world_id,guest.protagonist_id FROM player_main_worlds p
		JOIN world_states w ON w.id=p.world_id JOIN player_saves guest ON guest.account_id=$2
		WHERE w.owner_id=$1 AND w.mode_key=$3 AND w.retired_at IS NULL`, owner, account, layout.Parent).Scan(&world, &character)
	return world, character, err
}
