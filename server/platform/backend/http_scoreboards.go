package backend

import (
	"context"
	"net/http"
	"strconv"
	"time"

	app "github.com/kiroeko/astra-wanderer/server/platform/application/scoreboards"
	scoreboardhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
)

type scoreboardCallerKey struct{}

func (a *API) registerScoreboardRoutes() {
	queries := app.NewQueries(a.store.Scoreboards)
	scoreboardhttp.RegisterScoreboardRoutes(a.mux, a.protectScoreboardPlayer, a.scoreboardOperations(queries))
}

func (a *API) protectScoreboardPlayer(pattern string, endpoint scoreboardhttp.Endpoint) http.Handler {
	return a.endpointHandler(pattern, 5*time.Second, func(w http.ResponseWriter, r *http.Request) error {
		user, err := a.authenticate(r, "game")
		if err != nil {
			return err
		}
		ctx := context.WithValue(r.Context(), scoreboardCallerKey{}, gameOperationCaller(user))
		return endpoint(w, r.WithContext(ctx))
	})
}

func (a *API) scoreboardOperations(queries app.Queries) app.Queries {
	return app.Queries{
		Directory: func(ctx context.Context, request app.PageRequest) (scoreboards.Directory, error) {
			caller, _ := ctx.Value(scoreboardCallerKey{}).(OperationCaller)
			return runRESTOperation(a, ctx, "scoreboards.directory", &caller, PageHookInput(request),
				func(ctx context.Context, page PageHookInput) (scoreboards.Directory, error) {
					return queries.Directory(ctx, app.PageRequest{Cursor: page.Cursor, Limit: page.Limit})
				})
		},
		Entries: func(ctx context.Context, request app.EntriesRequest) (scoreboards.Page, error) {
			caller, _ := ctx.Value(scoreboardCallerKey{}).(OperationCaller)
			scope := RankScopeHookInput{Resource: request.Board, Window: rankWindowHook(request.Window), FromRank: request.FromRank}
			return runRankPageOperation(a, ctx, caller, "scoreboards.list", scope, request.Cursor, request.Limit,
				func(ctx context.Context, page PageHookInput) (scoreboards.Page, error) {
					request.Cursor, request.Limit = page.Cursor, page.Limit
					return queries.Entries(ctx, request)
				})
		},
		Around: func(ctx context.Context, board, participant string, window *uint64, limit int) (scoreboards.Page, error) {
			caller, _ := ctx.Value(scoreboardCallerKey{}).(OperationCaller)
			scope := RankScopeHookInput{Resource: board, Participant: participant, Window: rankWindowHook(window)}
			return runRankPageOperation(a, ctx, caller, "scoreboards.around", scope, "", limit,
				func(ctx context.Context, page PageHookInput) (scoreboards.Page, error) {
					if page.Cursor != "" {
						return scoreboards.Page{}, ErrInvalid
					}
					return queries.Around(ctx, board, participant, window, page.Limit)
				})
		},
		Lookup: func(ctx context.Context, board string, window *uint64, participants []string) (scoreboards.Page, error) {
			caller, _ := ctx.Value(scoreboardCallerKey{}).(OperationCaller)
			scope := RankScopeHookInput{Resource: board, Window: rankWindowHook(window)}
			input := ScoreboardLookupHookInput{RankScopeHookInput: scope, Participants: participants}
			return runRESTOperation(a, ctx, "scoreboards.lookup", &caller, input,
				func(ctx context.Context, projected ScoreboardLookupHookInput) (scoreboards.Page, error) {
					if projected.RankScopeHookInput != scope {
						return scoreboards.Page{}, ErrInvalid
					}
					return queries.Lookup(ctx, board, window, projected.Participants)
				})
		},
		Windows: func(ctx context.Context, board string, before uint64, limit int) (scoreboards.WindowsPage, error) {
			caller, _ := ctx.Value(scoreboardCallerKey{}).(OperationCaller)
			return runRankPageOperation(a, ctx, caller, "scoreboards.windows", RankScopeHookInput{Resource: board},
				strconv.FormatUint(before, 10), limit, func(ctx context.Context, page PageHookInput) (scoreboards.WindowsPage, error) {
					boundary, err := strconv.ParseUint(page.Cursor, 10, 64)
					if err != nil {
						return scoreboards.WindowsPage{}, ErrInvalid
					}
					return queries.Windows(ctx, board, boundary, page.Limit)
				})
		},
	}
}
