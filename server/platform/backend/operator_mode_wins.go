package backend

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
)

type operatorModeWin struct {
	Character string `json:"character_id"`
	Name      string `json:"name"`
	Wins      string `json:"wins"`
	Rank      uint64 `json:"rank"`
}

type operatorModeWinPage struct {
	Entries    []operatorModeWin `json:"entries"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

type operatorModeSeasonPage struct {
	Seasons    []Season `json:"seasons"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

func (a *API) registerOperatorModeWinsRoutes() {
	const path = "/v1/admin/rankings/modes/{mode}"
	a.operator("GET "+path+"/wins", "rankings.read", a.operatorModeWins)
	a.operator("GET "+path+"/seasons", "rankings.read", a.operatorModeSeasons)
}

func (a *API) operatorModeWins(w http.ResponseWriter, r *http.Request, _ Identity) error {
	mode := r.PathValue("mode")
	if definition, exists := a.rooms.modes[mode]; !exists || !definition.Ranked {
		return ErrNotFound
	}
	query, limit, err := keysetPageQuery(r, "season", "character_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	season, character, after := query.Get("season"), query.Get("character_id"), query.Get("after")
	var scores LeaderboardPage
	if character == "" {
		scores, err = a.store.Leaderboard(ctx, mode, season, after, limit)
	} else {
		if !ValidKey(character, 64) || after != "" || season != "" && !ValidKey(season, 64) {
			return ErrInvalid
		}
		if err := a.store.requireLeaderboardSeason(ctx, mode, season); err != nil {
			return err
		}
		// A one-entry window keeps the same absolute rank as the player board.
		scores, err = a.store.LeaderboardAround(ctx, mode, season, character, 1)
		if errors.Is(err, ErrNotFound) {
			err = nil
		}
	}
	if err != nil {
		return err
	}
	page := operatorModeWinPage{Entries: make([]operatorModeWin, 0, len(scores.Entries)), NextCursor: scores.Next}
	for _, score := range scores.Entries {
		page.Entries = append(page.Entries, operatorModeWin{
			Character: score.Character, Name: score.Name, Wins: strconv.FormatUint(score.Wins, 10), Rank: score.Rank,
		})
	}
	return Respond(w, page, nil)
}

func (a *API) operatorModeSeasons(w http.ResponseWriter, r *http.Request, _ Identity) error {
	mode := r.PathValue("mode")
	if definition, exists := a.rooms.modes[mode]; !exists || !definition.Ranked {
		return ErrNotFound
	}
	query, limit, err := keysetPageQuery(r)
	if err != nil {
		return err
	}
	page, err := a.store.listOperatorModeSeasons(r.Context(), mode, query.Get("after"), limit)
	return Respond(w, page, err)
}

func (s *Store) listOperatorModeSeasons(ctx context.Context, mode, cursor string, limit int) (operatorModeSeasonPage, error) {
	scope := "operator-mode-seasons:" + mode
	after, err := parseKeysetCursor(scope, cursor)
	if err != nil {
		return operatorModeSeasonPage{}, err
	}
	var startsAt time.Time
	if after != "" {
		err := s.db.QueryRowContext(ctx, `SELECT starts_at FROM seasons WHERE id = $1 AND mode_key = $2`, after, mode).Scan(&startsAt)
		if IsMissing(err) {
			return operatorModeSeasonPage{}, ErrInvalid
		}
		if err != nil {
			return operatorModeSeasonPage{}, err
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, mode_key, name, starts_at, ends_at FROM seasons WHERE mode_key = $1
		AND ($2 = '' OR starts_at < $3 OR (starts_at = $3 AND id > $2))
		ORDER BY starts_at DESC, id LIMIT $4`, mode, after, startsAt, limit+1)
	if err != nil {
		return operatorModeSeasonPage{}, err
	}
	defer rows.Close()
	page := operatorModeSeasonPage{Seasons: make([]Season, 0, limit)}
	for rows.Next() {
		if len(page.Seasons) == limit {
			page.NextCursor = keysetCursor(scope, page.Seasons[limit-1].ID)
			break
		}
		var season Season
		if err := rows.Scan(&season.ID, &season.Mode, &season.Name, &season.StartsAt, &season.EndsAt); err != nil {
			return operatorModeSeasonPage{}, err
		}
		page.Seasons = append(page.Seasons, season)
	}
	return page, rows.Err()
}
