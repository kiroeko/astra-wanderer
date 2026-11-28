package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
)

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
	exists, err := seasons.Exists(ctx, s.db, mode, season)
	if err != nil {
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
