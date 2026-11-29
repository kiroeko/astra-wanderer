package backend

import (
	"database/sql"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

const (
	operatorScoreboardCreate            = "create_scoreboard"
	operatorScoreboardDelete            = "delete_scoreboard"
	operatorScoreboardCorrect           = "correct_scoreboard_entry"
	operatorScoreboardDeleteEntry       = "delete_scoreboard_entry"
	operatorScoreboardHistoricalCorrect = "correct_historical_scoreboard_entry"
	operatorScoreboardHistoricalHide    = "hide_historical_scoreboard_entry"
)

type operatorScoreboardEntry struct {
	scoreboards.Entry
	Revision string `json:"revision"`
}

type operatorScoreboardPage struct {
	Board   scoreboards.Board         `json:"board"`
	Window  scoreboards.Window        `json:"window"`
	Entries []operatorScoreboardEntry `json:"entries"`
	Next    string                    `json:"next_cursor,omitempty"`
}

type operatorScoreboardEntryVersion struct {
	WindowID   *uint64 `json:"window_id"`
	Revision   string  `json:"revision"`
	Reason     string  `json:"reason"`
	Historical bool    `json:"historical,omitempty"`
}

type operatorScoreboardEntryScore struct {
	Score     *int64 `json:"score,omitempty"`
	Secondary *int64 `json:"secondary_score,omitempty"`
}

type operatorScoreboardEntryChange struct {
	Character  string `json:"character_id"`
	WindowID   uint64 `json:"window_id"`
	Revision   string `json:"revision"`
	Historical bool   `json:"historical,omitempty"`
	operatorScoreboardEntryScore
}

func (score operatorScoreboardEntryScore) value() *scoring.Value {
	if score.Score == nil {
		return nil
	}
	return &scoring.Value{Score: *score.Score, Secondary: *score.Secondary}
}

func (a *API) registerOperatorScoreboardRoutes() {
	const base = "/v1/admin/scoreboards"
	a.operator("GET "+base, "rankings.read", a.operatorScoreboardList)
	a.operator("POST "+base, "rankings.write", a.operatorCreateScoreboard)
	a.operator("GET "+base+"/{board}", "rankings.read", a.operatorScoreboardEntries)
	a.operator("GET "+base+"/{board}/windows", "rankings.read", a.operatorScoreboardWindows)
	a.operator("DELETE "+base+"/{id}", "rankings.delete", a.operatorDeleteScoreboard)
	a.operator("PUT "+base+"/{id}/entries/{character}", "rankings.write", a.operatorCorrectScoreboardEntry)
	a.operator("DELETE "+base+"/{id}/entries/{character}", "rankings.delete", a.operatorDeleteScoreboardEntry)
}

func (a *API) operatorScoreboardList(w http.ResponseWriter, r *http.Request, _ Identity) error {
	limit, err := leaderboardLimit(r, 32)
	if err != nil {
		return err
	}
	page, err := a.store.Scoreboards.List(r.Context(), r.URL.Query().Get("after"), limit)
	return Respond(w, page, err)
}

func (a *API) operatorScoreboardEntries(w http.ResponseWriter, r *http.Request, _ Identity) error {
	limit, err := leaderboardLimit(r, 20)
	if err != nil || limit < 1 || limit > 100 {
		return ErrInvalid
	}
	window, err := scoreWindowQuery(r)
	if err != nil {
		return err
	}
	query := r.URL.Query()
	character, after := query.Get("character_id"), query.Get("after")
	key := r.PathValue("board")
	var page scoreboards.Page
	if character != "" {
		if after != "" {
			return ErrInvalid
		}
		page, err = a.store.Scoreboards.Character(r.Context(), key, character, window)
	} else {
		page, err = a.store.Scoreboards.Entries(r.Context(), key, window, after, limit)
	}
	if err != nil {
		return err
	}
	entries := make([]operatorScoreboardEntry, len(page.Entries))
	for i, entry := range page.Entries {
		entries[i] = operatorScoreboardEntry{Entry: entry, Revision: strconv.FormatInt(entry.Revision, 10)}
	}
	return Respond(w, operatorScoreboardPage{Board: page.Board, Window: page.Window, Entries: entries, Next: page.Next}, nil)
}

func (a *API) operatorScoreboardWindows(w http.ResponseWriter, r *http.Request, _ Identity) error {
	limit, err := leaderboardLimit(r, 20)
	if err != nil {
		return err
	}
	var before uint64
	if raw := r.URL.Query().Get("before"); raw != "" {
		before, err = strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return ErrInvalid
		}
	}
	page, err := a.store.Scoreboards.Windows(r.Context(), r.PathValue("board"), before, limit)
	return Respond(w, page, err)
}

func (a *API) operatorCreateScoreboard(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		scoreboards.Definition
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	definition, err := scoreboards.NormalizeDefinition(input.Definition)
	if err != nil {
		return err
	}
	ctx := r.Context()
	board, err := recordOperatorChange(ctx, a.store, actor, "rankings.write", r.Header.Get("Idempotency-Key"),
		operatorScoreboardCreate, definition.Key, input.Reason, definition, func(tx *sql.Tx) (scoreboards.Board, error) {
			return scoreboards.CreateUniqueTx(ctx, tx, definition)
		})
	return Respond(w, board, err)
}

func (a *API) operatorDeleteScoreboard(w http.ResponseWriter, r *http.Request, actor Identity) error {
	id := r.PathValue("id")
	if !scoreboards.ValidID(id) {
		return ErrInvalid
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	ctx := r.Context()
	_, err := recordOperatorChange(ctx, a.store, actor, "rankings.delete", r.Header.Get("Idempotency-Key"),
		operatorScoreboardDelete, id, input.Reason, struct{}{}, func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, scoreboards.DeleteRequiredTx(ctx, tx, id)
		})
	return emptyResponse(w, err)
}

func (a *API) operatorCorrectScoreboardEntry(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		operatorScoreboardEntryVersion
		operatorScoreboardEntryScore
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if input.Score == nil || input.Secondary == nil || !scoring.Valid(*input.Score) || !scoring.Valid(*input.Secondary) {
		return ErrInvalid
	}
	err := a.changeOperatorScoreboardEntry(r, actor, operatorScoreboardCorrect, input.operatorScoreboardEntryVersion, input.operatorScoreboardEntryScore)
	return emptyResponse(w, err)
}

func (a *API) operatorDeleteScoreboardEntry(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input operatorScoreboardEntryVersion
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	err := a.changeOperatorScoreboardEntry(r, actor, operatorScoreboardDeleteEntry, input, operatorScoreboardEntryScore{})
	return emptyResponse(w, err)
}

func (a *API) changeOperatorScoreboardEntry(r *http.Request, actor Identity, action string, version operatorScoreboardEntryVersion, score operatorScoreboardEntryScore) error {
	id, character := r.PathValue("id"), r.PathValue("character")
	revision, err := strconv.ParseInt(version.Revision, 10, 64)
	if !scoreboards.ValidID(id) || !ValidKey(character, 64) || version.WindowID == nil || err != nil ||
		revision < 1 || strconv.FormatInt(revision, 10) != version.Revision {
		return ErrInvalid
	}
	ctx := r.Context()
	change := operatorScoreboardEntryChange{
		Character: character, WindowID: *version.WindowID, Revision: version.Revision, Historical: version.Historical,
		operatorScoreboardEntryScore: score,
	}
	permission := "rankings.write"
	hide := action == operatorScoreboardDeleteEntry
	if hide {
		permission = "rankings.delete"
	}
	if change.Historical {
		action = operatorScoreboardHistoricalCorrect
		if hide {
			action = operatorScoreboardHistoricalHide
		}
	}
	_, err = recordOperatorChange(ctx, a.store, actor, permission, r.Header.Get("Idempotency-Key"),
		action, id, version.Reason, change, func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, scoreboards.ReviseEntryTx(ctx, tx, id, scoreboards.EntryRevision{
				Character: character, WindowID: change.WindowID, Revision: revision, Historical: change.Historical,
				Score: score.value(),
			})
		})
	return err
}
