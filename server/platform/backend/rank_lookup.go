package backend

import (
	"context"
	"database/sql"
	"net/http"
)

const maxRankLookupCharacters = 64

type rankLookupInput struct {
	Characters []string `json:"character_ids"`
}

func validRankLookup(characters []string) bool {
	if len(characters) == 0 || len(characters) > maxRankLookupCharacters {
		return false
	}
	for _, character := range characters {
		if !ValidKey(character, 64) {
			return false
		}
	}
	return true
}

func readRankLookup(w http.ResponseWriter, r *http.Request) ([]string, error) {
	var input rankLookupInput
	if err := ReadJSON(w, r, &input); err != nil {
		return nil, err
	}
	return input.Characters, nil
}

// LookupLeaderboard returns public absolute ranks in board order for the supplied characters.
func (s *Store) LookupLeaderboard(ctx context.Context, mode, season string, characters []string) ([]LeaderboardEntry, error) {
	if !ValidKey(mode, 64) || season != "" && !ValidKey(season, 64) || !validRankLookup(characters) {
		return nil, ErrInvalid
	}
	if err := s.requireLeaderboardSeason(ctx, mode, season); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `WITH ranked AS (
		SELECT character_id, wins, row_number() OVER (ORDER BY wins DESC, character_id) AS place
		FROM leaderboard_scores WHERE mode_key = $1 AND season_id = $2
	) SELECT ranked.character_id, c.name, ranked.wins, ranked.place
	FROM ranked JOIN characters c ON c.id = ranked.character_id
	WHERE ranked.character_id = ANY($3::varchar[]) ORDER BY ranked.place`, mode, season, characters)
	if err != nil {
		return nil, err
	}
	return readLeaderboardEntries(rows, len(characters))
}

// LookupScoreboard returns public absolute ranks from the chosen or current window.
func (s *Store) LookupScoreboard(ctx context.Context, key string, windowID *uint64, characters []string) (ScoreboardPage, error) {
	if !validRankLookup(characters) {
		return ScoreboardPage{}, ErrInvalid
	}
	return readScoreboard(ctx, s, key, func(tx *sql.Tx, board Scoreboard, clock scoreboardClock) (ScoreboardPage, error) {
		window, err := clock.selectedWindow(windowID)
		if err != nil {
			return ScoreboardPage{}, err
		}
		rows, err := tx.QueryContext(ctx, `WITH ranked AS (
			SELECT e.character_id, e.published_score, e.published_secondary_score, e.submissions,
			row_number() OVER (ORDER BY `+scoreOrdering(board.Order, false, "e.published_score", "e.published_secondary_score")+`) AS place
			FROM scoreboard_entries e WHERE e.board_id = $1 AND e.window_id = $2 AND e.published_active
		) SELECT ranked.character_id, c.name, ranked.published_score, ranked.published_secondary_score, ranked.submissions, ranked.place
		FROM ranked JOIN characters c ON c.id = ranked.character_id
		WHERE ranked.character_id = ANY($3::varchar[]) ORDER BY ranked.place`, board.ID, window.ID, characters)
		if err != nil {
			return ScoreboardPage{}, err
		}
		defer rows.Close()
		page := ScoreboardPage{Board: board, Window: window, Entries: make([]ScoreboardEntry, 0, len(characters))}
		for rows.Next() {
			var entry ScoreboardEntry
			if err := rows.Scan(&entry.Character, &entry.Name, &entry.Score, &entry.Secondary, &entry.Submissions, &entry.Rank); err != nil {
				return ScoreboardPage{}, err
			}
			page.Entries = append(page.Entries, entry)
		}
		return page, rows.Err()
	})
}

// LookupTournamentRanks reads the public ranks of the supplied characters in one tournament.
func (s *Store) LookupTournamentRanks(ctx context.Context, tournament string, characters []string) ([]TournamentRank, error) {
	if !ValidKey(tournament, 64) || !validRankLookup(characters) {
		return nil, ErrInvalid
	}
	return readTournamentBoard(ctx, s, tournament, func(tx *sql.Tx, maxAttempts uint32) ([]TournamentRank, error) {
		rows, err := tx.QueryContext(ctx, `WITH boundary AS (
			SELECT `+publicTournamentRankKeys+publicTournamentRanks+` AND e.character_id = ANY($2::varchar[])
			ORDER BY e.published_primary DESC, e.published_secondary DESC, e.character_id DESC LIMIT 1
		), ranked AS (
			SELECT e.character_id, e.published_wins, e.attempts_used, e.extra_attempts,
			COALESCE(e.historical_score, e.score) AS score, COALESCE(e.historical_secondary_score, e.secondary_score) AS secondary_score,
			e.published_primary, e.published_secondary,
			row_number() OVER (ORDER BY `+publicTournamentRankKeys+`) AS place`+publicTournamentRanks+`
			AND `+tournamentRankKey+` <= (SELECT published_primary, published_secondary, character_id FROM boundary)
		) SELECT ranked.character_id, c.name, ranked.published_wins, ranked.attempts_used, ranked.extra_attempts,
			ranked.score, ranked.secondary_score, ranked.published_primary::text, ranked.published_secondary, ranked.place
		FROM ranked JOIN characters c ON c.id = ranked.character_id
		WHERE ranked.character_id = ANY($2::varchar[]) ORDER BY ranked.place`, tournament, characters)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		entries := make([]TournamentRank, 0, len(characters))
		for rows.Next() {
			entry, err := scanTournamentRank(rows, maxAttempts, true)
			if err != nil {
				return nil, err
			}
			entries = append(entries, entry)
		}
		return entries, rows.Err()
	})
}
