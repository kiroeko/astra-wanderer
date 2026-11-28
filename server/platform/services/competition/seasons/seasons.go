// Package seasons owns ranked modes and mode-specific seasons.
package seasons

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalid = errors.New("invalid season")
	ErrOverlap = errors.New("season overlaps an existing season in this mode")
)

var seasonKey = regexp.MustCompile("^[A-Za-z0-9_.-]{1,64}$")

const columns = "id, mode_key, name, starts_at, ends_at"

// Season is a half-open ranking interval for one mode.
type Season struct {
	ID       string    `json:"id"`
	Mode     string    `json:"mode"`
	Name     string    `json:"name"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

type Page struct {
	Seasons    []Season
	NextAnchor string
}

func normalize(mode, name string, start, end, now time.Time) (Season, error) {
	name = strings.TrimSpace(name)
	start, end = start.UTC().Truncate(time.Microsecond), end.UTC().Truncate(time.Microsecond)
	if !seasonKey.MatchString(mode) || name == "" || !utf8.ValidString(name) ||
		utf8.RuneCountInString(name) > 32 || strings.ContainsAny(name, "\x00\r\n\t") ||
		!start.Before(end) || start.Before(now.UTC().Add(-time.Minute)) {
		return Season{}, ErrInvalid
	}
	return Season{Mode: mode, Name: name, StartsAt: start, EndsAt: end}, nil
}

// Create serializes overlapping season checks across all hosts of a mode
// using the ranked_modes row. Seasons touching at one boundary are allowed.
func Create(ctx context.Context, db *sql.DB, mode, name string, start, end time.Time) (Season, error) {
	season, err := normalize(mode, name, start, end, time.Now())
	if err != nil {
		return Season{}, err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Season{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO ranked_modes (mode_key) VALUES ($1)
		ON CONFLICT (mode_key) DO UPDATE SET mode_key = EXCLUDED.mode_key`, mode); err != nil {
		return Season{}, err
	}
	var overlap bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM seasons WHERE mode_key = $1 AND starts_at < $2 AND ends_at > $3)`,
		mode, season.EndsAt, season.StartsAt).Scan(&overlap); err != nil {
		return Season{}, err
	}
	if overlap {
		return Season{}, ErrOverlap
	}
	season.ID = rand.Text()
	if _, err := tx.ExecContext(ctx, `INSERT INTO seasons (id, mode_key, name, starts_at, ends_at)
		VALUES ($1, $2, $3, $4, $5)`, season.ID, season.Mode, season.Name, season.StartsAt, season.EndsAt); err != nil {
		return Season{}, err
	}
	return season, tx.Commit()
}

// List returns seasons newest first. An anchor is the last ID from a previous
// page of the same mode. The caller may seal it in an API cursor.
func List(ctx context.Context, db *sql.DB, mode, after string, limit int) (Page, error) {
	if !seasonKey.MatchString(mode) || (after != "" && !seasonKey.MatchString(after)) || limit < 1 || limit > 100 {
		return Page{}, ErrInvalid
	}
	var start time.Time
	if after != "" {
		err := db.QueryRowContext(ctx, "SELECT starts_at FROM seasons WHERE id = $1 AND mode_key = $2", after, mode).Scan(&start)
		if errors.Is(err, sql.ErrNoRows) {
			return Page{}, ErrInvalid
		}
		if err != nil {
			return Page{}, err
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT `+columns+` FROM seasons WHERE mode_key = $1
		AND ($2 = '' OR starts_at < $3 OR (starts_at = $3 AND id > $2))
		ORDER BY starts_at DESC, id LIMIT $4`, mode, after, start, limit+1)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	page := Page{Seasons: make([]Season, 0, limit)}
	for rows.Next() {
		if len(page.Seasons) == limit {
			page.NextAnchor = page.Seasons[limit-1].ID
			break
		}
		var season Season
		if err := rows.Scan(&season.ID, &season.Mode, &season.Name, &season.StartsAt, &season.EndsAt); err != nil {
			return Page{}, err
		}
		page.Seasons = append(page.Seasons, season)
	}
	return page, rows.Err()
}

func Exists(ctx context.Context, db *sql.DB, mode, id string) (bool, error) {
	var exists bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM seasons WHERE id = $1 AND mode_key = $2)", id, mode).Scan(&exists)
	return exists, err
}

// ActiveID resolves the season at the result's time inside its scoring
// transaction. An empty ID identifies an unseasoned result.
func ActiveID(ctx context.Context, tx *sql.Tx, mode string, instant time.Time) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM seasons
		WHERE mode_key = $1 AND starts_at <= $2 AND ends_at > $2`, mode, instant).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return id, err
}
