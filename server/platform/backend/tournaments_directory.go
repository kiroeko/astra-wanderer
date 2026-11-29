package backend

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

func (a *API) listPlayerTournaments(w http.ResponseWriter, r *http.Request, user Identity) error {
	input, err := readTournamentDirectory(r, false)
	if err != nil {
		return err
	}
	page, err := runGameREST(a, r, user, "tournaments.directory", input,
		func(ctx context.Context, projected TournamentDirectoryHookInput) (tournaments.Directory, error) {
			return a.store.Tournaments.List(ctx, projected.Filter, projected.Cursor, projected.Limit)
		})
	return Respond(w, page, err)
}

func (a *API) listOperatorTournaments(w http.ResponseWriter, r *http.Request, _ Identity) error {
	input, err := readTournamentDirectory(r, true)
	if err != nil {
		return err
	}
	page, err := a.store.Tournaments.List(r.Context(), input.Filter, input.Cursor, input.Limit)
	return Respond(w, page, err)
}

func (a *API) getOperatorTournament(w http.ResponseWriter, r *http.Request, _ Identity) error {
	id := r.PathValue("id")
	if !ValidKey(id, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	instance, err := a.store.Tournaments.Get(r.Context(), id)
	return Respond(w, instance, err)
}

func readTournamentDirectory(r *http.Request, operator bool) (TournamentDirectoryHookInput, error) {
	filters := []string{"mode", "starts_before", "ends_after"}
	if operator {
		filters = append(filters, "id", "name")
	}
	query, limit, err := keysetPageQuery(r, filters...)
	if err != nil {
		return TournamentDirectoryHookInput{}, err
	}
	filter := tournaments.Filter{ID: query.Get("id"), Name: strings.TrimSpace(query.Get("name")), Mode: query.Get("mode")}
	for key, destination := range map[string]*time.Time{"starts_before": &filter.StartsBefore, "ends_after": &filter.EndsAfter} {
		if raw := query.Get(key); raw != "" {
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || parsed.IsZero() {
				return TournamentDirectoryHookInput{}, ErrInvalid
			}
			*destination = parsed
		}
	}
	return TournamentDirectoryHookInput{Filter: filter, PageHookInput: PageHookInput{Cursor: query.Get("after"), Limit: limit}}, nil
}
