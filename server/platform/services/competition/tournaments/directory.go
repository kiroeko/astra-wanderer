package tournaments

import (
	"context"
	"encoding/base64"
	"net/url"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type Directory struct {
	Tournaments []Instance `json:"tournaments"`
	NextCursor  string     `json:"next_cursor,omitempty"`
}

type Filter struct {
	ID           string
	Name         string
	Mode         string
	StartsBefore time.Time
	EndsAfter    time.Time
}

// List returns schedules newest first with optional identity, name, mode and time filters.
func (s Repository) List(ctx context.Context, filter Filter, after string, limit int) (Directory, error) {
	if filter.Mode != "" && !keys.Valid(filter.Mode, 64) || filter.ID != "" && !keys.Valid(filter.ID, 64) ||
		filter.Name != "" && !keys.ValidDisplayName(filter.Name) || limit < 1 || limit > 100 ||
		!validTournamentFilterTime(filter.StartsBefore) || !validTournamentFilterTime(filter.EndsAfter) ||
		!filter.StartsBefore.IsZero() && !filter.EndsAfter.IsZero() && !filter.EndsAfter.Before(filter.StartsBefore) {
		return Directory{}, ErrInvalid
	}
	filterKey := filter.Mode + "/" + filter.StartsBefore.UTC().Format(time.RFC3339Nano) + "/" + filter.EndsAfter.UTC().Format(time.RFC3339Nano) + "/"
	if filter.ID != "" || filter.Name != "" {
		filterKey += filter.ID + "/" + url.QueryEscape(filter.Name) + "/"
	}
	var boundary *time.Time
	var id string
	if after != "" {
		if len(after) > 400 {
			return Directory{}, ErrInvalid
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(after)
		text, matches := strings.CutPrefix(string(raw), filterKey)
		instant, foundID, found := strings.Cut(text, "/")
		startsAt, timeErr := time.Parse(time.RFC3339Nano, instant)
		if err != nil || !matches || !found || timeErr != nil || startsAt.IsZero() || !validTournamentFilterTime(startsAt) || !keys.Valid(foundID, 64) {
			return Directory{}, ErrInvalid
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
		return Directory{}, err
	}
	defer rows.Close()
	page := Directory{Tournaments: make([]Instance, 0, limit)}
	for rows.Next() {
		if len(page.Tournaments) == limit {
			last := page.Tournaments[limit-1]
			page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(filterKey + last.StartsAt.UTC().Format(time.RFC3339Nano) + "/" + last.ID))
			break
		}
		instance, err := scanTournament(rows)
		if err != nil {
			return Directory{}, err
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

// LookupDefinitions preserves request order and omits duplicate and missing instances.
func (s Repository) LookupDefinitions(ctx context.Context, ids []string) ([]Instance, error) {
	if len(ids) > 64 {
		return nil, ErrInvalid
	}
	for _, id := range ids {
		if !keys.Valid(id, 64) {
			return nil, ErrInvalid
		}
	}
	events := make([]Instance, 0, len(ids))
	if len(ids) == 0 {
		return events, nil
	}
	rows, err := s.db.QueryContext(ctx, `WITH requested AS (
        SELECT id AS target_id, min(position) AS position
        FROM unnest($1::varchar[]) WITH ORDINALITY AS input(id, position)
        GROUP BY id
    ) SELECT `+tournamentColumns+` FROM requested JOIN tournaments ON id = target_id ORDER BY requested.position`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		instance, err := scanTournament(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, instance)
	}
	return events, rows.Err()
}
