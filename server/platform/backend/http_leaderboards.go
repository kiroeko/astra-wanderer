package backend

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
)

func (a *API) registerLeaderboardRoutes() {
	a.registerScoreboardRoutes()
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

func (a *API) registerScoreboardRoutes() {
	a.Protect("POST /v1/scoreboards/{board}/lookup", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		window, err := scoreWindowQuery(r)
		if err != nil {
			return err
		}
		characters, err := readRankLookup(w, r)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("board"), Window: rankWindowHook(window)}
		page, err := runRankLookupREST(a, r, user, "scoreboards.lookup", scope, characters,
			func(ctx context.Context, projected []string) (scoreboards.Page, error) {
				return a.store.Scoreboards.Lookup(ctx, scope.Resource, window, projected)
			})
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/scoreboards", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		limit, err := leaderboardLimit(r, 32)
		if err != nil {
			return err
		}
		input := PageHookInput{Cursor: r.URL.Query().Get("after"), Limit: limit}
		page, err := runGameREST(a, r, user, "scoreboards.directory", input,
			func(ctx context.Context, projected PageHookInput) (scoreboards.Directory, error) {
				return a.store.Scoreboards.List(ctx, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/scoreboards/{board}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		limit, err := leaderboardLimit(r, 20)
		if err != nil {
			return err
		}
		window, err := scoreWindowQuery(r)
		if err != nil {
			return err
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query["from_rank"]) > 0 && (len(query["after"]) > 1 ||
			len(query["window"]) > 1 || len(query["limit"]) > 1) {
			return ErrInvalid
		}
		after := query.Get("after")
		rank, err := scoreRankQuery(query["from_rank"], after)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("board"), Window: rankWindowHook(window), FromRank: rank}
		page, err := runRankPageREST(a, r, user, "scoreboards.list", scope, after, limit,
			func(ctx context.Context, projected PageHookInput) (scoreboards.Page, error) {
				if rank != 0 {
					if projected.Cursor != "" {
						return scoreboards.Page{}, ErrInvalid
					}
					return a.store.Scoreboards.EntriesFromRank(ctx, scope.Resource, window, rank, projected.Limit)
				}
				return a.store.Scoreboards.Entries(ctx, scope.Resource, window, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/scoreboards/{board}/around/{character}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		limit, err := leaderboardLimit(r, 11)
		if err != nil {
			return err
		}
		window, err := scoreWindowQuery(r)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("board"), Character: r.PathValue("character"), Window: rankWindowHook(window)}
		page, err := runRankPageREST(a, r, user, "scoreboards.around", scope, "", limit,
			func(ctx context.Context, projected PageHookInput) (scoreboards.Page, error) {
				if projected.Cursor != "" {
					return scoreboards.Page{}, ErrInvalid
				}
				return a.store.Scoreboards.Around(ctx, scope.Resource, scope.Character, window, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/scoreboards/{board}/windows", func(w http.ResponseWriter, r *http.Request, user Identity) error {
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
		scope := RankScopeHookInput{Resource: r.PathValue("board")}
		page, err := runRankPageREST(a, r, user, "scoreboards.windows", scope, strconv.FormatUint(before, 10), limit,
			func(ctx context.Context, projected PageHookInput) (scoreboards.WindowsPage, error) {
				boundary, err := strconv.ParseUint(projected.Cursor, 10, 64)
				if err != nil {
					return scoreboards.WindowsPage{}, ErrInvalid
				}
				return a.store.Scoreboards.Windows(ctx, scope.Resource, boundary, projected.Limit)
			})
		return Respond(w, page, err)
	})
}

const maxPublicScoreboardStartRank = 10_000

func scoreRankQuery(values []string, after string) (int64, error) {
	if len(values) == 0 {
		return 0, nil
	}
	if len(values) != 1 || after != "" {
		return 0, ErrInvalid
	}
	rank, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || rank < 1 || rank > maxPublicScoreboardStartRank {
		return 0, ErrInvalid
	}
	return rank, nil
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
