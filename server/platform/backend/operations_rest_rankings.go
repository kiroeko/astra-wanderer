package backend

import (
	"context"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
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
	PageHookInput
}

type RankLookupHookInput struct {
	RankScopeHookInput
	Characters []string `json:"character_ids"`
}

type ScoreboardLookupHookInput struct {
	RankScopeHookInput
	Participants []string `json:"participant_ids"`
}

type TournamentDirectoryHookInput struct {
	Filter tournaments.Filter
	PageHookInput
}

func rankingRESTOperations() []Operation {
	return []Operation{
		restOperation[RankLookupHookInput, LeaderboardPage]("leaderboards.lookup"),
		restOperation[RankScopeHookInput, []seasons.Season]("leaderboards.seasons"),
		restOperation[RankPageHookInput, LeaderboardPage]("leaderboards.list"),
		restOperation[RankPageHookInput, LeaderboardPage]("leaderboards.around"),
		restOperation[ScoreboardLookupHookInput, scoreboards.Page]("scoreboards.lookup"),
		restOperation[PageHookInput, scoreboards.Directory]("scoreboards.directory"),
		restOperation[RankPageHookInput, scoreboards.Page]("scoreboards.list"),
		restOperation[RankPageHookInput, scoreboards.Page]("scoreboards.around"),
		restOperation[RankPageHookInput, scoreboards.WindowsPage]("scoreboards.windows"),
		restOperation[TournamentDirectoryHookInput, tournaments.Directory]("tournaments.directory"),
		restOperation[RankPageHookInput, tournaments.RankPage]("tournaments.ranks"),
		restOperation[RankLookupHookInput, tournaments.RankPage]("tournaments.lookup"),
		restOperation[RankPageHookInput, tournaments.RankPage]("tournaments.around"),
		restOperation[RankScopeHookInput, EmptyOperationInput]("tournaments.join"),
	}
}

func rankWindowHook(window *uint64) string {
	if window == nil {
		return ""
	}
	return strconv.FormatUint(*window, 10)
}

func runRankPageREST[O any](a *API, r *http.Request, user Identity, id string, scope RankScopeHookInput,
	cursor string, limit int, execute func(context.Context, PageHookInput) (O, error)) (O, error) {
	return runRankPageOperation(a, r.Context(), gameOperationCaller(user), id, scope, cursor, limit, execute)
}

func runRankPageOperation[O any](a *API, ctx context.Context, caller OperationCaller, id string, scope RankScopeHookInput,
	cursor string, limit int, execute func(context.Context, PageHookInput) (O, error)) (O, error) {
	return runRESTOperation(a, ctx, id, &caller, RankPageHookInput{scope, PageHookInput{Cursor: cursor, Limit: limit}},
		func(ctx context.Context, projected RankPageHookInput) (O, error) {
			if projected.RankScopeHookInput != scope {
				var zero O
				return zero, ErrInvalid
			}
			return execute(ctx, projected.PageHookInput)
		})
}

func runRankLookupREST[O any](a *API, r *http.Request, user Identity, id string, scope RankScopeHookInput,
	characters []string, execute func(context.Context, []string) (O, error)) (O, error) {
	return runRankLookupOperation(a, r.Context(), gameOperationCaller(user), id, scope, characters, execute)
}

func runRankLookupOperation[O any](a *API, ctx context.Context, caller OperationCaller, id string, scope RankScopeHookInput,
	characters []string, execute func(context.Context, []string) (O, error)) (O, error) {
	return runRESTOperation(a, ctx, id, &caller, RankLookupHookInput{scope, characters},
		func(ctx context.Context, projected RankLookupHookInput) (O, error) {
			if projected.RankScopeHookInput != scope {
				var zero O
				return zero, ErrInvalid
			}
			return execute(ctx, projected.Characters)
		})
}
