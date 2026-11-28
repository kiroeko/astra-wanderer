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
	Mode         string
	StartsBefore time.Time
	EndsAfter    time.Time
}

func (a *API) listPlayerTournaments(w http.ResponseWriter, r *http.Request, user Identity) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ErrInvalid
	}
	for key, values := range query {
		if len(values) != 1 || key != "mode" && key != "starts_before" && key != "ends_after" && key != "after" && key != "limit" {
			return ErrInvalid
		}
	}
	filter := TournamentFilter{Mode: query.Get("mode")}
	for key, value := range map[string]*time.Time{"starts_before": &filter.StartsBefore, "ends_after": &filter.EndsAfter} {
		if raw := query.Get(key); raw != "" {
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || parsed.IsZero() {
				return ErrInvalid
			}
			*value = parsed
		}
	}
	limit, err := leaderboardLimit(r, 32)
	if err != nil {
		return err
	}
	input := TournamentDirectoryHookInput{Filter: filter, PageHookInput: PageHookInput{Cursor: query.Get("after"), Limit: limit}}
	page, err := runGameREST(a, r, user, "tournaments.directory", input,
		func(ctx context.Context, projected TournamentDirectoryHookInput) (TournamentDirectory, error) {
			return a.store.ListTournaments(ctx, projected.Filter, projected.Cursor, projected.Limit)
		})
	return Respond(w, page, err)
}

// ListTournaments lists schedules newest first, optionally by mode and time-window overlap.
func (s *Store) ListTournaments(ctx context.Context, filter TournamentFilter, after string, limit int) (TournamentDirectory, error) {
	if filter.Mode != "" && !ValidKey(filter.Mode, 64) || limit < 1 || limit > 100 ||
		!validTournamentFilterTime(filter.StartsBefore) || !validTournamentFilterTime(filter.EndsAfter) ||
		!filter.StartsBefore.IsZero() && !filter.EndsAfter.IsZero() && !filter.EndsAfter.Before(filter.StartsBefore) {
		return TournamentDirectory{}, ErrInvalid
	}
	filterKey := filter.Mode + "/" + filter.StartsBefore.UTC().Format(time.RFC3339Nano) + "/" + filter.EndsAfter.UTC().Format(time.RFC3339Nano) + "/"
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
		ORDER BY starts_at DESC, id DESC LIMIT $6`, filter.Mode, tournamentFilterTime(filter.StartsBefore),
		tournamentFilterTime(filter.EndsAfter), boundary, id, limit+1)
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
