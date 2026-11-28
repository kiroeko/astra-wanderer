package backend

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type TournamentDirectory struct {
	Tournaments []Tournament `json:"tournaments"`
	NextCursor  string       `json:"next_cursor,omitempty"`
}

type TournamentFilter struct {
	ID           string
	Name         string
	Mode         string
	StartsBefore time.Time
	EndsAfter    time.Time
}

func (a *API) listPlayerTournaments(w http.ResponseWriter, r *http.Request, user Identity) error {
	input, err := readTournamentDirectory(r, false)
	if err != nil {
		return err
	}
	page, err := runGameREST(a, r, user, "tournaments.directory", input,
		func(ctx context.Context, projected TournamentDirectoryHookInput) (TournamentDirectory, error) {
			return a.store.ListTournaments(ctx, projected.Filter, projected.Cursor, projected.Limit)
		})
	return Respond(w, page, err)
}

func (a *API) listOperatorTournaments(w http.ResponseWriter, r *http.Request, _ Identity) error {
	input, err := readTournamentDirectory(r, true)
	if err != nil {
		return err
	}
	page, err := a.store.ListTournaments(r.Context(), input.Filter, input.Cursor, input.Limit)
	return Respond(w, page, err)
}

func (a *API) getOperatorTournament(w http.ResponseWriter, r *http.Request, _ Identity) error {
	id := r.PathValue("id")
	if !ValidKey(id, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	instance, err := scanTournament(a.store.db.QueryRowContext(r.Context(), `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1`, id))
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
	filter := TournamentFilter{ID: query.Get("id"), Name: strings.TrimSpace(query.Get("name")), Mode: query.Get("mode")}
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

// ListTournaments lists schedules newest first with optional identity, name, mode and time filters.
func (s *Store) ListTournaments(ctx context.Context, filter TournamentFilter, after string, limit int) (TournamentDirectory, error) {
	if filter.Mode != "" && !ValidKey(filter.Mode, 64) || filter.ID != "" && !ValidKey(filter.ID, 64) ||
		filter.Name != "" && !validName(filter.Name) || limit < 1 || limit > 100 ||
		!validTournamentFilterTime(filter.StartsBefore) || !validTournamentFilterTime(filter.EndsAfter) ||
		!filter.StartsBefore.IsZero() && !filter.EndsAfter.IsZero() && !filter.EndsAfter.Before(filter.StartsBefore) {
		return TournamentDirectory{}, ErrInvalid
	}
	filterKey := filter.Mode + "/" + filter.StartsBefore.UTC().Format(time.RFC3339Nano) + "/" + filter.EndsAfter.UTC().Format(time.RFC3339Nano) + "/"
	if filter.ID != "" || filter.Name != "" {
		filterKey += filter.ID + "/" + url.QueryEscape(filter.Name) + "/"
	}
	var boundary *time.Time
	var id string
	if after != "" {
		if len(after) > 400 {
			return TournamentDirectory{}, ErrInvalid
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(after)
		text, matches := strings.CutPrefix(string(raw), filterKey)
		instant, foundID, found := strings.Cut(text, "/")
		startsAt, timeErr := time.Parse(time.RFC3339Nano, instant)
		if err != nil || !matches || !found || timeErr != nil || startsAt.IsZero() || !validTournamentFilterTime(startsAt) || !ValidKey(foundID, 64) {
			return TournamentDirectory{}, ErrInvalid
		}
		boundary, id = &startsAt, foundID
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments
		WHERE ($1::varchar = '' OR mode_key = $1) AND ($2::timestamptz IS NULL OR starts_at < $2)
		AND ($3::timestamptz IS NULL OR ends_at > $3) AND ($4::timestamptz IS NULL OR (starts_at, id) < ($4, $5))
		AND ($7::varchar = '' OR id = $7)
		AND ($8::text = '' OR strpos(lower(name COLLATE "und-x-icu"), lower($8 COLLATE "und-x-icu")) > 0)
		ORDER BY starts_at DESC, id DESC LIMIT $6`, filter.Mode, tournamentFilterTime(filter.StartsBefore),
		tournamentFilterTime(filter.EndsAfter), boundary, id, limit+1, filter.ID, filter.Name)
	if err != nil {
		return TournamentDirectory{}, err
	}
	defer rows.Close()
	page := TournamentDirectory{Tournaments: make([]Tournament, 0, limit)}
	for rows.Next() {
		if len(page.Tournaments) == limit {
			last := page.Tournaments[limit-1]
			page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(filterKey + last.StartsAt.UTC().Format(time.RFC3339Nano) + "/" + last.ID))
			break
		}
		instance, err := scanTournament(rows)
		if err != nil {
			return TournamentDirectory{}, err
		}
		page.Tournaments = append(page.Tournaments, instance)
	}
	return page, rows.Err()
}

func validTournamentFilterTime(value time.Time) bool {
	return value.IsZero() || value.Year() >= 1000 && value.Year() <= 9999 && value.Equal(value.Truncate(time.Microsecond))
}

func tournamentFilterTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return &value
}
