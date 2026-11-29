package backend

import (
	"context"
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
