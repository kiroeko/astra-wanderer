package backend

import (
	"net/http"
	"strconv"
)

func (a *API) registerLeaderboardRoutes() {
	a.registerScoreboardRoutes()
	a.Protect("POST /v1/leaderboards/{mode}/lookup", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		mode := r.PathValue("mode")
		if _, ok := a.rooms.modes[mode]; !ok {
			return ErrNotFound
		}
		characters, err := readRankLookup(w, r)
		if err != nil {
			return err
		}
		entries, err := a.store.LookupLeaderboard(r.Context(), mode, r.URL.Query().Get("season"), characters)
		return Respond(w, LeaderboardPage{Entries: entries}, err)
	})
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
	a.Protect("POST /v1/scoreboards/{board}/lookup", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		window, err := scoreWindowQuery(r)
		if err != nil {
			return err
		}
		characters, err := readRankLookup(w, r)
		if err != nil {
			return err
		}
		page, err := a.store.LookupScoreboard(r.Context(), r.PathValue("board"), window, characters)
		return Respond(w, page, err)
	})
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
		window, err := scoreWindowQuery(r)
		if err != nil {
			return err
		}
		page, err := a.store.scoreboardEntries(r.Context(), r.PathValue("board"), window, r.URL.Query().Get("after"), limit)
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/scoreboards/{board}/around/{character}", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		limit, err := leaderboardLimit(r, 11)
		if err != nil {
			return err
		}
		window, err := scoreWindowQuery(r)
		if err != nil {
			return err
		}
		page, err := a.store.scoreboardAround(r.Context(), r.PathValue("board"), r.PathValue("character"), window, limit)
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/scoreboards/{board}/windows", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		limit, err := leaderboardLimit(r, 20)
		if err != nil {
			return err
		}
		var before uint64
		if raw := r.URL.Query().Get("before"); raw != "" {
			before, err = strconv.ParseUint(raw, 10, 64)
			if err != nil {
				return ErrInvalid
			}
		}
		page, err := a.store.ScoreboardWindows(r.Context(), r.PathValue("board"), before, limit)
		return Respond(w, page, err)
	})
}

func scoreWindowQuery(r *http.Request) (*uint64, error) {
	raw := r.URL.Query().Get("window")
	if raw == "" {
		return nil, nil
	}
	window, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return nil, ErrInvalid
	}
	return &window, nil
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
