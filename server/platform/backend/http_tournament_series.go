package backend

import (
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func (a *API) registerTournamentSeriesRoutes() {
	list := func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		limit, err := leaderboardLimit(r, 50)
		if err != nil {
			return err
		}
		series, err := a.store.Tournaments.ListSeries(r.Context(), r.URL.Query().Get("after"), limit)
		return Respond(w, series, err)
	}
	instances := func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		limit, err := leaderboardLimit(r, 50)
		if err != nil {
			return err
		}
		var before *time.Time
		if raw := r.URL.Query().Get("before"); raw != "" {
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return ErrInvalid
			}
			before = &parsed
		}
		page, err := a.store.Tournaments.SeriesInstances(r.Context(), r.PathValue("key"), before, limit)
		return Respond(w, page, err)
	}
	a.Protect("GET /v1/tournaments/series", list)
	a.Protect("GET /v1/tournaments/series/{key}/instances", instances)
	a.operator("GET /v1/admin/tournaments/series", "tournaments.read", list)
	a.operator("GET /v1/admin/tournaments/series/{key}/instances", "tournaments.read", instances)
	a.operator("POST /v1/admin/tournaments/series", "tournaments.write", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var definition tournaments.SeriesDefinition
		if err := ReadJSON(w, r, &definition); err != nil {
			return err
		}
		mode, exists := a.rooms.modes[definition.Mode]
		if !exists || definition.Scoring != tournaments.Scores && !mode.Ranked {
			return ErrInvalid
		}
		created, err := a.store.createTournamentSeries(r.Context(), user.ID, definition)
		return Respond(w, created, err)
	})
}
