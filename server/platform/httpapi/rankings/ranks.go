// Package rankings shares rank request contracts across competition features.
package rankings

import (
	"context"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type RankScopeHookInput struct {
	Resource    string `json:"resource"`
	Season      string `json:"season,omitempty"`
	Window      string `json:"window,omitempty"`
	Character   string `json:"character_id,omitempty"`
	Participant string `json:"participant_id,omitempty"`
	FromRank    int64  `json:"from_rank,omitempty"`
}

type RankPageHookInput struct {
	RankScopeHookInput
	httpapi.PageInput
}

type RankLookupHookInput struct {
	RankScopeHookInput
	Characters []string `json:"character_ids"`
}

type LookupRequest struct {
	Characters []string `json:"character_ids"`
}

func Limit(r *http.Request, fallback int) (int, error) {
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			return 0, httpjson.ErrInvalid
		}
		return limit, nil
	}
	return fallback, nil
}
func ReadLookup(w http.ResponseWriter, r *http.Request) ([]string, error) {
	var input LookupRequest
	if err := httpjson.Read(w, r, &input); err != nil {
		return nil, err
	}
	return input.Characters, nil
}

func Page[O any](r *http.Request, actor identity.Identity, run httpapi.GameOperation[RankPageHookInput, O],
	scope RankScopeHookInput, cursor string, limit int, query func(context.Context, httpapi.PageInput) (O, error)) (O, error) {
	return run.Invoke(r.Context(), actor, RankPageHookInput{scope, httpapi.PageInput{Cursor: cursor, Limit: limit}},
		func(ctx context.Context, projected RankPageHookInput) (O, error) {
			if projected.RankScopeHookInput != scope {
				var zero O
				return zero, httpjson.ErrInvalid
			}
			return query(ctx, projected.PageInput)
		})
}

func Lookup[O any](r *http.Request, actor identity.Identity, run httpapi.GameOperation[RankLookupHookInput, O],
	scope RankScopeHookInput, characters []string, query func(context.Context, []string) (O, error)) (O, error) {
	return run.Invoke(r.Context(), actor, RankLookupHookInput{scope, characters},
		func(ctx context.Context, projected RankLookupHookInput) (O, error) {
			if projected.RankScopeHookInput != scope {
				var zero O
				return zero, httpjson.ErrInvalid
			}
			return query(ctx, projected.Characters)
		})
}
