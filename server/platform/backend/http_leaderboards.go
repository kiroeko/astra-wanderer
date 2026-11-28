package backend

import (
	"net/http"
	"strconv"
)

func (a *API) registerLeaderboardRoutes() {
	a.registerScoreboardRoutes()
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
		limit, err := leaderboardLimit(r, 20)
		if err != nil {
			return err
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
		limit, err := leaderboardLimit(r, 11)
		if err != nil {
			return err
		}
		page, err := a.store.LeaderboardAround(r.Context(), mode, query.Get("season"), r.PathValue("character"), limit)
		return Respond(w, page, err)
	})
}

func (a *API) registerScoreboardRoutes() {
	a.Protect("GET /v1/scoreboards", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		limit, err := leaderboardLimit(r, 32)
		if err != nil {
			return err
		}
		page, err := a.store.ListScoreboards(r.Context(), r.URL.Query().Get("after"), limit)
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/scoreboards/{board}", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		limit, err := leaderboardLimit(r, 20)
		if err != nil {
			return err
		}
		page, err := a.store.ScoreboardEntries(r.Context(), r.PathValue("board"), r.URL.Query().Get("after"), limit)
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/scoreboards/{board}/around/{character}", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		limit, err := leaderboardLimit(r, 11)
		if err != nil {
			return err
		}
		page, err := a.store.ScoreboardAround(r.Context(), r.PathValue("board"), r.PathValue("character"), limit)
		return Respond(w, page, err)
	})
}

func leaderboardLimit(r *http.Request, fallback int) (int, error) {
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			return 0, ErrInvalid
		}
		return limit, nil
	}
	return fallback, nil
}
