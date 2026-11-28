package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
)

type operatorTournamentRank struct {
	Character        string `json:"character_id"`
	Name             string `json:"name"`
	Wins             string `json:"wins"`
	Rank             uint64 `json:"rank,omitempty"`
	AttemptsUsed     string `json:"attempts_used"`
	ExtraAttempts    uint32 `json:"extra_attempts"`
	Revision         string `json:"revision"`
	Disqualified     bool   `json:"disqualified"`
	HistoricalHidden bool   `json:"historical_hidden"`
}

func (e operatorTournamentRank) hidden() bool { return e.Disqualified || e.HistoricalHidden }

type operatorTournamentRankPage struct {
	Tournament         Tournament               `json:"tournament"`
	Entries            []operatorTournamentRank `json:"entries"`
	Editable           bool                     `json:"editable"`
	HistoricalEditable bool                     `json:"historical_editable"`
	NextCursor         string                   `json:"next_cursor,omitempty"`
}

type tournamentRankPosition struct {
	hidden    bool
	wins      string
	character string
}

func (p tournamentRankPosition) cursor(tournament string) string {
	value := strings.Join([]string{tournament, strconv.FormatBool(p.hidden), p.wins, p.character}, ":")
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func parseTournamentRankCursor(tournament, cursor string) (tournamentRankPosition, error) {
	const maxCursorBytes = 2*64 + len("false") + 20 + 3
	if len(cursor) > base64.RawURLEncoding.EncodedLen(maxCursorBytes) {
		return tournamentRankPosition{}, ErrInvalid
	}
	value, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return tournamentRankPosition{}, ErrInvalid
	}
	parts := strings.Split(string(value), ":")
	if len(parts) != 4 || parts[0] != tournament || (parts[1] != "true" && parts[1] != "false") || !ValidKey(parts[3], 64) {
		return tournamentRankPosition{}, ErrInvalid
	}
	if _, err := parseTournamentWinCount(parts[2]); err != nil {
		return tournamentRankPosition{}, err
	}
	return tournamentRankPosition{hidden: parts[1] == "true", wins: parts[2], character: parts[3]}, nil
}

func parseTournamentWinCount(value string) (uint64, error) {
	wins, err := strconv.ParseUint(value, 10, 64)
	if err != nil || value != strconv.FormatUint(wins, 10) {
		return 0, ErrInvalid
	}
	return wins, nil
}

func (s *Store) operatorTournamentRanks(ctx context.Context, tournament, character, cursor string, limit int) (operatorTournamentRankPage, error) {
	if !ValidKey(tournament, 64) || character != "" && (!ValidKey(character, 64) || cursor != "") || limit < 1 || limit > 100 {
		return operatorTournamentRankPage{}, ErrInvalid
	}
	var after tournamentRankPosition
	if cursor != "" {
		var err error
		after, err = parseTournamentRankCursor(tournament, cursor)
		if err != nil {
			return operatorTournamentRankPage{}, err
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return operatorTournamentRankPage{}, err
	}
	defer tx.Rollback()
	instance, err := scanTournament(tx.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1`, tournament))
	if err != nil {
		return operatorTournamentRankPage{}, err
	}
	entries, err := readOperatorTournamentRanks(ctx, tx, tournament, character, after, limit+1)
	if err != nil {
		return operatorTournamentRankPage{}, err
	}
	if len(entries) > 0 && !entries[0].hidden() {
		rank := uint64(1)
		if cursor != "" || character != "" {
			first := entries[0]
			// Use the same score and tie-break order as the player board.
			err = tx.QueryRowContext(ctx, `SELECT 1 +
				(SELECT COUNT(*) FROM tournament_entries WHERE tournament_id = $1 AND NOT published_hidden AND published_wins > $2::text::numeric) +
				(SELECT COUNT(*) FROM tournament_entries WHERE tournament_id = $1 AND NOT published_hidden AND published_wins = $2::text::numeric AND character_id < $3)`,
				tournament, first.Wins, first.Character).Scan(&rank)
			if err != nil {
				return operatorTournamentRankPage{}, err
			}
		}
		for i := range entries {
			if entries[i].hidden() {
				break
			}
			entries[i].Rank = rank + uint64(i)
		}
	}
	editable, err := tournamentRankEditable(ctx, tx, instance)
	if err != nil {
		return operatorTournamentRankPage{}, err
	}
	page := operatorTournamentRankPage{Tournament: instance, Entries: entries, Editable: editable,
		HistoricalEditable: instance.SettledAt != nil}
	if len(entries) > limit {
		page.Entries = entries[:limit]
		last := entries[limit-1]
		page.NextCursor = (tournamentRankPosition{hidden: last.hidden(), wins: last.Wins, character: last.Character}).cursor(tournament)
	}
	return page, tx.Commit()
}

func tournamentRankEditable(ctx context.Context, tx *sql.Tx, instance Tournament) (bool, error) {
	if instance.SettledAt != nil {
		return false, nil
	}
	var editable bool
	err := tx.QueryRowContext(ctx, `SELECT statement_timestamp() >= $1 AND statement_timestamp() < $2`,
		instance.StartsAt, instance.EndsAt).Scan(&editable)
	return editable, err
}

func readOperatorTournamentRanks(ctx context.Context, tx *sql.Tx, tournament, character string, after tournamentRankPosition,
	limit int) ([]operatorTournamentRank, error) {
	query := `SELECT e.character_id, c.name, e.published_wins::text, e.attempts_used::text, e.extra_attempts,
		COALESCE(e.historical_revision, e.revision)::text, e.disqualified, e.historical_hidden
		FROM tournament_entries e JOIN characters c ON c.id = e.character_id
		WHERE e.tournament_id = $1`
	args := []any{tournament, limit}
	switch {
	case character != "":
		query += ` AND e.character_id = $3`
		args = append(args, character)
	case after.character != "":
		query += ` AND (e.published_hidden, -e.published_wins, e.character_id) > ($3::boolean, -($4::text::numeric), $5)`
		args = append(args, after.hidden, after.wins, after.character)
	}
	rows, err := tx.QueryContext(ctx, query+` ORDER BY e.published_hidden, -e.published_wins, e.character_id LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]operatorTournamentRank, 0, limit)
	for rows.Next() {
		var entry operatorTournamentRank
		if err := rows.Scan(&entry.Character, &entry.Name, &entry.Wins, &entry.AttemptsUsed, &entry.ExtraAttempts,
			&entry.Revision, &entry.Disqualified, &entry.HistoricalHidden); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

type operatorTournamentRankChange struct {
	Revision   string `json:"revision"`
	Reason     string `json:"reason"`
	Historical bool   `json:"historical,omitempty"`
}

func (s *Store) changeOperatorTournamentRank(ctx context.Context, actor Identity, requestKey, tournament, character string,
	input operatorTournamentRankChange, wins *string) error {
	revision, err := strconv.ParseInt(input.Revision, 10, 64)
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) || err != nil || revision < 1 || input.Revision != strconv.FormatInt(revision, 10) {
		return ErrInvalid
	}
	action := "disqualify_tournament_entry"
	permission := "rankings.delete"
	var newWins uint64
	if wins != nil {
		newWins, err = parseTournamentWinCount(*wins)
		if err != nil {
			return err
		}
		action = "correct_tournament_rank"
		permission = "rankings.write"
	}
	if input.Historical {
		action = "hide_historical_tournament_entry"
		if wins != nil {
			action = "correct_historical_tournament_rank"
		}
	}
	auditInput := struct {
		Character string  `json:"character_id"`
		Revision  string  `json:"revision"`
		Wins      *string `json:"wins,omitempty"`
	}{Character: character, Revision: input.Revision, Wins: wins}
	_, err = recordOperatorChange(ctx, s, actor, permission, requestKey, action, tournament, input.Reason, auditInput, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, updateTournamentRank(ctx, tx, tournament, character, revision, newWins, wins == nil, input.Historical)
	})
	return err
}

func updateTournamentRank(ctx context.Context, tx *sql.Tx, tournament, character string, revision int64, wins uint64, hide, historical bool) error {
	// Keep the tournament lock before the entry lock, as on the scoring path.
	instance, err := scanTournament(tx.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1 FOR SHARE`, tournament))
	if err != nil {
		return err
	}
	var attempts uint64
	var currentRevision int64
	var hidden bool
	err = tx.QueryRowContext(ctx, `SELECT attempts_used, COALESCE(historical_revision, revision), published_hidden FROM tournament_entries
		WHERE tournament_id = $1 AND character_id = $2 FOR UPDATE`, tournament, character).Scan(&attempts, &currentRevision, &hidden)
	if IsMissing(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if historical != (instance.SettledAt != nil) || revision != currentRevision {
		return ErrConflict
	}
	if !historical {
		editable, err := tournamentRankEditable(ctx, tx, instance)
		if err != nil {
			return err
		}
		if !editable {
			return ErrConflict
		}
	}
	if hidden {
		return ErrTournamentEntryDisqualified
	}
	if wins > attempts {
		return ErrInvalid
	}
	var newWins any
	if !hide {
		newWins = strconv.FormatUint(wins, 10)
	}
	if historical {
		// A publication correction must leave scoring, settlement, and late lifecycle callbacks intact.
		_, err = tx.ExecContext(ctx, `UPDATE tournament_entries SET historical_wins = COALESCE($1::text::numeric, historical_wins),
			historical_hidden = $2, historical_revision = COALESCE(historical_revision, revision) + 1
			WHERE tournament_id = $3 AND character_id = $4`, newWins, hide, tournament, character)
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tournament_entries SET wins = COALESCE($1::text::numeric, wins),
		disqualified = $2, revision = revision + 1 WHERE tournament_id = $3 AND character_id = $4`,
		newWins, hide, tournament, character)
	return err
}

func (a *API) registerOperatorTournamentRankRoutes() {
	const ranks = "/v1/admin/tournaments/{id}/rankings"
	a.operator("GET "+ranks, "rankings.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		limit, err := leaderboardLimit(r, 50)
		if err != nil {
			return err
		}
		query := r.URL.Query()
		page, err := a.store.operatorTournamentRanks(r.Context(), r.PathValue("id"), query.Get("character_id"), query.Get("after"), limit)
		return Respond(w, page, err)
	})
	a.operator("PUT "+ranks+"/{character}", "rankings.write", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		var input struct {
			operatorTournamentRankChange
			Wins string `json:"wins"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, a.store.changeOperatorTournamentRank(r.Context(), actor, r.Header.Get("Idempotency-Key"),
			r.PathValue("id"), r.PathValue("character"), input.operatorTournamentRankChange, &input.Wins))
	})
	a.operator("DELETE "+ranks+"/{character}", "rankings.delete", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		var input operatorTournamentRankChange
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, a.store.changeOperatorTournamentRank(r.Context(), actor, r.Header.Get("Idempotency-Key"),
			r.PathValue("id"), r.PathValue("character"), input, nil))
	})
}
