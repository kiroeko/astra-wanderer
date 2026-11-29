package backend

import (
	"context"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
)

func (a *API) registerLeaderboardRoutes() {
	a.Protect("POST /v1/leaderboards/{mode}/lookup", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		mode := r.PathValue("mode")
		if _, ok := a.rooms.modes[mode]; !ok {
			return ErrNotFound
		}
		characters, err := readRankLookup(w, r)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: mode, Season: r.URL.Query().Get("season")}
		page, err := runRankLookupREST(a, r, user, "leaderboards.lookup", scope, characters,
			func(ctx context.Context, projected []string) (LeaderboardPage, error) {
				entries, err := a.store.LookupLeaderboard(ctx, mode, scope.Season, projected)
				return LeaderboardPage{Entries: entries}, err
			})
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/leaderboards/{mode}/seasons", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		mode := r.PathValue("mode")
		if _, ok := a.rooms.modes[mode]; !ok {
			return ErrNotFound
		}
		scope := RankScopeHookInput{Resource: mode}
		result, err := runGameREST(a, r, user, "leaderboards.seasons", scope,
			func(ctx context.Context, projected RankScopeHookInput) ([]seasons.Season, error) {
				if projected != scope {
					return nil, ErrInvalid
				}
				page, err := seasons.List(ctx, a.store.db, mode, "", 50)
				return page.Seasons, seasonServiceError(err)
			})
		return Respond(w, result, err)
	})
	a.Protect("GET /v1/leaderboards/{mode}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		mode := r.PathValue("mode")
		if _, ok := a.rooms.modes[mode]; !ok {
			return ErrNotFound
		}
		query := r.URL.Query()
		limit, err := leaderboardLimit(r, 20)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: mode, Season: query.Get("season")}
		page, err := runRankPageREST(a, r, user, "leaderboards.list", scope, query.Get("after"), limit,
			func(ctx context.Context, projected PageHookInput) (LeaderboardPage, error) {
				return a.store.Leaderboard(ctx, mode, scope.Season, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/leaderboards/{mode}/around/{character}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		mode := r.PathValue("mode")
		if _, ok := a.rooms.modes[mode]; !ok {
			return ErrNotFound
		}
		query := r.URL.Query()
		limit, err := leaderboardLimit(r, 11)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: mode, Season: query.Get("season"), Character: r.PathValue("character")}
		page, err := runRankPageREST(a, r, user, "leaderboards.around", scope, "", limit,
			func(ctx context.Context, projected PageHookInput) (LeaderboardPage, error) {
				if projected.Cursor != "" {
					return LeaderboardPage{}, ErrInvalid
				}
				return a.store.LeaderboardAround(ctx, mode, scope.Season, scope.Character, projected.Limit)
			})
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
