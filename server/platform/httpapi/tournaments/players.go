// Package tournaments mounts tournaments independently of the game room host.
package tournaments

import (
	"context"
	"errors"
	"net/http"

	app "github.com/kiroeko/astra-wanderer/server/platform/application/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/rankings"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type Operations struct {
	Directory httpapi.GameOperation[DirectoryInput, tournaments.Directory]
	Ranks     httpapi.GameOperation[rankings.RankPageHookInput, tournaments.RankPage]
	Around    httpapi.GameOperation[rankings.RankPageHookInput, tournaments.RankPage]
	Lookup    httpapi.GameOperation[rankings.RankLookupHookInput, tournaments.RankPage]
	Enter     httpapi.GameChange[rankings.RankScopeHookInput]
}

func RegisterPlayers(player httpapi.Player, useCases *app.Players, operations Operations) error {
	if player == nil || useCases == nil {
		return errors.New("tournaments require player authentication and entry access")
	}
	player("GET /v1/tournaments", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		input, err := readTournamentDirectory(r, false)
		if err != nil {
			return err
		}
		page, err := operations.Directory.Invoke(r.Context(), user, input, func(ctx context.Context, projected DirectoryInput) (tournaments.Directory, error) {
			return useCases.Reads.List(ctx, projected.Filter, projected.Cursor, projected.Limit)
		})
		return httpjson.OK(w, page, err)
	})
	player("GET /v1/tournaments/series", seriesList(useCases.Reads))
	player("GET /v1/tournaments/series/{key}/instances", seriesInstances(useCases.Reads))
	player("GET /v1/tournaments/{id}/entries", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		entry, err := useCases.Entry(r.Context(), r.PathValue("id"), user.ID, r.URL.Query().Get("character_id"))
		return httpjson.OK(w, entry, err)
	})
	player("GET /v1/tournaments/{id}/leaderboard", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		limit, err := rankings.Limit(r, 100)
		if err != nil {
			return err
		}
		scope := rankings.RankScopeHookInput{Resource: r.PathValue("id")}
		page, err := rankings.Page(r, user, operations.Ranks, scope, r.URL.Query().Get("cursor"), limit,
			func(ctx context.Context, projected httpapi.PageInput) (tournaments.RankPage, error) {
				return useCases.Reads.Ranks(ctx, scope.Resource, projected.Cursor, projected.Limit)
			})
		return httpjson.OK(w, page, err)
	})
	player("POST /v1/tournaments/{id}/leaderboard/lookup", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		characters, err := rankings.ReadLookup(w, r)
		if err != nil {
			return err
		}
		scope := rankings.RankScopeHookInput{Resource: r.PathValue("id")}
		page, err := rankings.Lookup(r, user, operations.Lookup, scope, characters,
			func(ctx context.Context, projected []string) (tournaments.RankPage, error) {
				entries, err := useCases.Reads.LookupRanks(ctx, scope.Resource, projected)
				return tournaments.RankPage{Ranks: entries}, err
			})
		return httpjson.OK(w, page, err)
	})
	player("GET /v1/tournaments/{id}/leaderboard/around/{character}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		limit, err := rankings.Limit(r, 11)
		if err != nil {
			return err
		}
		scope := rankings.RankScopeHookInput{Resource: r.PathValue("id"), Character: r.PathValue("character")}
		page, err := rankings.Page(r, user, operations.Around, scope, r.URL.Query().Get("cursor"), limit,
			func(ctx context.Context, projected httpapi.PageInput) (tournaments.RankPage, error) {
				return useCases.Reads.RanksAround(ctx, scope.Resource, scope.Character, projected.Cursor, projected.Limit)
			})
		return httpjson.OK(w, page, err)
	})
	player("POST /v1/tournaments/{id}/entries", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			Character string `json:"character_id"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		scope := rankings.RankScopeHookInput{Resource: r.PathValue("id"), Character: input.Character}
		return httpjson.NoContent(w, operations.Enter.Invoke(r.Context(), user, scope,
			func(ctx context.Context, projected rankings.RankScopeHookInput) error {
				if projected != scope {
					return httpjson.ErrInvalid
				}
				return useCases.Enter(ctx, scope.Resource, user.ID, scope.Character)
			}))
	})

	return nil
}
