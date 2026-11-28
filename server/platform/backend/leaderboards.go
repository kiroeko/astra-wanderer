package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

type Season struct {
	ID       string    `json:"id"`
	Mode     string    `json:"mode"`
	Name     string    `json:"name"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

type LeaderboardEntry struct {
	Character string `json:"character_id"`
	Name      string `json:"name"`
	Wins      uint64 `json:"wins"`
	Rank      uint64 `json:"rank"`
}

type LeaderboardPage struct {
	Entries []LeaderboardEntry `json:"entries"`
	Next    string             `json:"next_cursor,omitempty"`
}

type boardPosition struct {
	Mode      string
	Season    string
	Wins      uint64
	Character string
}

func (s *Store) CreateSeason(ctx context.Context, mode, name string, start, end time.Time) (Season, error) {
	name = strings.TrimSpace(name)
	start, end = start.UTC().Truncate(time.Microsecond), end.UTC().Truncate(time.Microsecond)
	if !ValidKey(mode, 64) || !validName(name) || !start.Before(end) || start.Before(time.Now().UTC().Add(-time.Minute)) {
		return Season{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Season, error) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ranked_modes (mode_key) VALUES ($1) ON CONFLICT (mode_key) DO UPDATE SET mode_key = EXCLUDED.mode_key`, mode); err != nil {
			return Season{}, err
		}
		var overlaps bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM seasons WHERE mode_key = $1 AND starts_at < $2 AND ends_at > $3)`,
			mode, end, start).Scan(&overlaps); err != nil {
			return Season{}, err
		}
		if overlaps {
			return Season{}, ErrConflict
		}
		season := Season{ID: rand.Text(), Mode: mode, Name: name, StartsAt: start, EndsAt: end}
		_, err := tx.ExecContext(ctx, `INSERT INTO seasons (id, mode_key, name, starts_at, ends_at) VALUES ($1, $2, $3, $4, $5)`,
			season.ID, season.Mode, season.Name, season.StartsAt, season.EndsAt)
		return season, err
	})
}

func (s *Store) Seasons(ctx context.Context, mode string) ([]Season, error) {
	if !ValidKey(mode, 64) {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, mode_key, name, starts_at, ends_at FROM seasons
		WHERE mode_key = $1 ORDER BY starts_at DESC, id LIMIT 50`, mode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]Season, 0)
	for rows.Next() {
		var season Season
		if err := rows.Scan(&season.ID, &season.Mode, &season.Name, &season.StartsAt, &season.EndsAt); err != nil {
			return nil, err
		}
		list = append(list, season)
	}
	return list, rows.Err()
}

func (s *Store) Leaderboard(ctx context.Context, mode, season, after string, limit int) (LeaderboardPage, error) {
	if !ValidKey(mode, 64) || season != "" && !ValidKey(season, 64) || len(after) > 512 || limit < 1 || limit > 100 {
		return LeaderboardPage{}, ErrInvalid
	}
	if err := s.requireLeaderboardSeason(ctx, mode, season); err != nil {
		return LeaderboardPage{}, err
	}
	var position boardPosition
	if after != "" {
		data, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || json.Unmarshal(data, &position) != nil || position.Mode != mode || position.Season != season ||
			!ValidKey(position.Character, 64) {
			return LeaderboardPage{}, ErrInvalid
		}
	}
	rows, err := s.db.QueryContext(ctx, `WITH ranked AS (
		SELECT ls.character_id, c.name, ls.wins, ROW_NUMBER() OVER (ORDER BY ls.wins DESC, ls.character_id) AS place
		FROM leaderboard_scores ls JOIN characters c ON c.id = ls.character_id WHERE ls.mode_key = $1 AND ls.season_id = $2
	) SELECT character_id, name, wins, place FROM ranked WHERE ($3::text = '' OR wins < $4 OR (wins = $4 AND character_id > $3))
	ORDER BY wins DESC, character_id LIMIT $5`, mode, season, position.Character, position.Wins, limit+1)
	if err != nil {
		return LeaderboardPage{}, err
	}
	entries, err := readLeaderboardEntries(rows, limit+1)
	if err != nil {
		return LeaderboardPage{}, err
	}
	page := LeaderboardPage{Entries: entries}
	if len(page.Entries) > limit {
		page.Entries = page.Entries[:limit]
		last := page.Entries[limit-1]
		data, err := json.Marshal(boardPosition{Mode: mode, Season: season, Wins: last.Wins, Character: last.Character})
		if err != nil {
			return LeaderboardPage{}, err
		}
		page.Next = base64.RawURLEncoding.EncodeToString(data)
	}
	return page, nil
}

func (s *Store) requireLeaderboardSeason(ctx context.Context, mode, season string) error {
	if season == "" {
		return nil
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM seasons WHERE id = $1 AND mode_key = $2)`, season, mode).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return nil
}

// LeaderboardAround returns a bounded window containing the named character's
// rank. Near either end the window shifts to include other available entries.
func (s *Store) LeaderboardAround(ctx context.Context, mode, season, character string, limit int) (LeaderboardPage, error) {
	if !ValidKey(mode, 64) || season != "" && !ValidKey(season, 64) ||
		!ValidKey(character, 64) || limit < 1 || limit > 100 {
		return LeaderboardPage{}, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `WITH ranked AS (
		SELECT ls.character_id, c.name, ls.wins,
			ROW_NUMBER() OVER (ORDER BY ls.wins DESC, ls.character_id) AS place, COUNT(*) OVER () AS total
		FROM leaderboard_scores ls JOIN characters c ON c.id = ls.character_id
		WHERE ls.mode_key = $1 AND ls.season_id = $2
	), bounds AS (
		SELECT GREATEST(1, LEAST(place - $3, total - $4 + 1)) AS first_place
		FROM ranked WHERE character_id = $5
	)
	SELECT character_id, name, wins, place FROM ranked CROSS JOIN bounds
	WHERE place >= first_place AND place < first_place + $4 ORDER BY place`, mode, season, (limit-1)/2, limit, character)
	if err != nil {
		return LeaderboardPage{}, err
	}
	entries, err := readLeaderboardEntries(rows, limit)
	if err != nil {
		return LeaderboardPage{}, err
	}
	if len(entries) == 0 {
		return LeaderboardPage{}, ErrNotFound
	}
	return LeaderboardPage{Entries: entries}, nil
}

func readLeaderboardEntries(rows *sql.Rows, capacity int) ([]LeaderboardEntry, error) {
	defer rows.Close()
	list := make([]LeaderboardEntry, 0, capacity)
	for rows.Next() {
		var entry LeaderboardEntry
		if err := rows.Scan(&entry.Character, &entry.Name, &entry.Wins, &entry.Rank); err != nil {
			return nil, err
		}
		list = append(list, entry)
	}
	return list, rows.Err()
}

func addRankedWin(ctx context.Context, tx *sql.Tx, mode, season, character string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO leaderboard_scores (mode_key, season_id, character_id, wins)
		VALUES ($1, '', $2, 1) ON CONFLICT (mode_key, season_id, character_id)
		DO UPDATE SET wins = leaderboard_scores.wins + 1`, mode, character)
	if err != nil || season == "" {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO leaderboard_scores (mode_key, season_id, character_id, wins)
		VALUES ($1, $2, $3, 1) ON CONFLICT (mode_key, season_id, character_id)
		DO UPDATE SET wins = leaderboard_scores.wins + 1`, mode, season, character)
	return err
}
