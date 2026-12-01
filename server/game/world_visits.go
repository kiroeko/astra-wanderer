package game

import (
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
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
}

func (s *Service) requestPlayerWorld(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	owner, ctx := r.PathValue("owner"), r.Context()
	if !keys.Valid(owner, 64) || owner == user.ID || r.URL.RawQuery != "" {
		return postgres.ErrInvalid
	}
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		var world string
		if err := tx.QueryRowContext(ctx, `SELECT host.world_id FROM player_saves host JOIN player_saves guest ON guest.account_id=$2
			WHERE host.account_id=$1`, owner, user.ID).Scan(&world); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, admission.RequestVisitTx(ctx, tx, world, user.ID)
	})
	if postgres.IsMissing(err) {
		err = postgres.ErrNotFound
	}
	return httpjson.NoContent(w, err)
}
