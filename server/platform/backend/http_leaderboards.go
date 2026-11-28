package backend

import (
	"net/http"
	"strconv"
)

func (a *API) registerLeaderboardRoutes() {
	a.Protect("GET /v1/leaderboards/{mode}/seasons", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		mode := r.PathValue("mode")
		if _, ok := a.rooms.modes[mode]; !ok {
			return ErrNotFound
		}
		seasons, err := a.store.Seasons(r.Context(), mode)
		return Respond(w, seasons, err)
	})
	a.Protect("GET /v1/leaderboards/{mode}", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		mode := r.PathValue("mode")
		if _, ok := a.rooms.modes[mode]; !ok {
			return ErrNotFound
		}
		query := r.URL.Query()
		limit := 20
		if raw := query.Get("limit"); raw != "" {
			var err error
			if limit, err = strconv.Atoi(raw); err != nil {
				return ErrInvalid
			}
		}
		page, err := a.store.Leaderboard(r.Context(), mode, query.Get("season"), query.Get("after"), limit)
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/leaderboards/{mode}/around/{character}", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		mode := r.PathValue("mode")
		if _, ok := a.rooms.modes[mode]; !ok {
			return ErrNotFound
		}
		query := r.URL.Query()
		limit := 11
		if raw := query.Get("limit"); raw != "" {
			var err error
			if limit, err = strconv.Atoi(raw); err != nil {
				return ErrInvalid
			}
		}
		page, err := a.store.LeaderboardAround(r.Context(), mode, query.Get("season"), r.PathValue("character"), limit)
		return Respond(w, page, err)
	})
}
