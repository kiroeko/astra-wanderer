package backend

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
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
	Seasons    []seasons.Season `json:"seasons"`
	NextCursor string           `json:"next_cursor,omitempty"`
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
	scope := "operator-mode-seasons:" + mode
	after, err := parseKeysetCursor(scope, query.Get("after"))
	if err != nil {
		return err
	}
	page, err := seasons.List(r.Context(), a.store.db, mode, after, limit)
	if err != nil {
		return seasonServiceError(err)
	}
	result := operatorModeSeasonPage{Seasons: page.Seasons}
	if page.NextAnchor != "" {
		result.NextCursor = keysetCursor(scope, page.NextAnchor)
	}
	return Respond(w, result, nil)
}
