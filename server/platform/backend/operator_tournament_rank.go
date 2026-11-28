package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

type operatorTournamentRank struct {
	*scoring.Value
	position         tournamentScorePosition
	Character        string `json:"character_id"`
	Name             string `json:"name"`
	Wins             string `json:"wins"`
	Ranked           bool   `json:"ranked"`
	Rank             uint64 `json:"rank,omitempty"`
	AttemptsUsed     string `json:"attempts_used"`
	ExtraAttempts    uint32 `json:"extra_attempts"`
	Revision         string `json:"revision"`
	Disqualified     bool   `json:"disqualified"`
	HistoricalHidden bool   `json:"historical_hidden"`
}

func (e operatorTournamentRank) hidden() bool { return !e.Ranked }

type operatorTournamentRankPage struct {
	Tournament         Tournament               `json:"tournament"`
	Entries            []operatorTournamentRank `json:"entries"`
	Editable           bool                     `json:"editable"`
	HistoricalEditable bool                     `json:"historical_editable"`
	NextCursor         string                   `json:"next_cursor,omitempty"`
}

type tournamentRankPosition struct {
	hidden    bool
	position  tournamentScorePosition
	character string
}

func (p tournamentRankPosition) cursor(tournament string) string {
	value := strings.Join([]string{tournament, strconv.FormatBool(p.hidden), p.position.primary, strconv.FormatInt(p.position.secondary, 10), p.character}, ":")
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func parseTournamentRankCursor(tournament, cursor string) (tournamentRankPosition, error) {
	const maxCursorBytes = 2*64 + len("false") + 21 + 17 + 4
	if len(cursor) > base64.RawURLEncoding.EncodedLen(maxCursorBytes) {
		return tournamentRankPosition{}, ErrInvalid
	}
	value, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return tournamentRankPosition{}, ErrInvalid
	}
	parts := strings.Split(string(value), ":")
	if len(parts) != 5 || parts[0] != tournament || (parts[1] != "true" && parts[1] != "false") || !ValidKey(parts[4], 64) {
		return tournamentRankPosition{}, ErrInvalid
	}
	position, err := parseTournamentScorePosition(parts[2], parts[3])
	if err != nil {
		return tournamentRankPosition{}, err
	}
	return tournamentRankPosition{hidden: parts[1] == "true", position: position, character: parts[4]}, nil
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
			ahead, err := countTournamentRanksAhead(ctx, tx, tournament, first.position, first.Character)
			if err != nil {
				return operatorTournamentRankPage{}, err
			}
			rank += ahead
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
		page.NextCursor = (tournamentRankPosition{hidden: last.hidden(), position: last.position, character: last.Character}).cursor(tournament)
	}
	return page, tx.Commit()
}

func tournamentRankEditable(ctx context.Context, tx *sql.Tx, instance Tournament) (bool, error) {
	if instance.SettledAt != nil || instance.CanceledAt != nil {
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
		COALESCE(e.historical_revision, e.revision)::text, e.disqualified, e.historical_hidden, e.published_ranked,
		COALESCE(e.historical_score, e.score), COALESCE(e.historical_secondary_score, e.secondary_score),
		e.published_primary::text, e.published_secondary
		FROM tournament_entries e JOIN characters c ON c.id = e.character_id
		WHERE e.tournament_id = $1`
	args := []any{tournament, limit}
	switch {
	case character != "":
		query += ` AND e.character_id = $3`
		args = append(args, character)
	case after.character != "":
		query += ` AND (NOT e.published_ranked, e.published_primary, e.published_secondary, e.character_id) >
			($3::boolean, $4::text::numeric, $5::bigint, $6)`
		args = after.position.appendArgs(append(args, after.hidden), after.character)
	}
	rows, err := tx.QueryContext(ctx, query+` ORDER BY NOT e.published_ranked, e.published_primary, e.published_secondary, e.character_id LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]operatorTournamentRank, 0, limit)
	for rows.Next() {
		var entry operatorTournamentRank
		var score, secondary *int64
		if err := rows.Scan(&entry.Character, &entry.Name, &entry.Wins, &entry.AttemptsUsed, &entry.ExtraAttempts,
			&entry.Revision, &entry.Disqualified, &entry.HistoricalHidden, &entry.Ranked, &score, &secondary,
			&entry.position.primary, &entry.position.secondary); err != nil {
			return nil, err
		}
		entry.Value = scorePair(score, secondary)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

type operatorTournamentRankChange struct {
	Revision   string `json:"revision"`
	Reason     string `json:"reason"`
	Historical bool   `json:"historical,omitempty"`
}

type tournamentRankCorrection struct {
	Wins      *string `json:"wins,omitempty"`
	Score     *int64  `json:"score,omitempty"`
	Secondary *int64  `json:"secondary_score,omitempty"`
}

func (c tournamentRankCorrection) validate() error {
	if c.Wins != nil {
		if c.Score != nil || c.Secondary != nil {
			return ErrInvalid
		}
		_, err := parseTournamentWinCount(*c.Wins)
		return err
	}
	if c.Score == nil || c.Secondary == nil || !scoring.Valid(*c.Score) || !scoring.Valid(*c.Secondary) {
		return ErrInvalid
	}
	return nil
}

func (s *Store) changeOperatorTournamentRank(ctx context.Context, actor Identity, requestKey, tournament, character string,
	input operatorTournamentRankChange, correction *tournamentRankCorrection) error {
	revision, err := strconv.ParseInt(input.Revision, 10, 64)
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) || err != nil || revision < 1 || input.Revision != strconv.FormatInt(revision, 10) {
		return ErrInvalid
	}
	action, permission := "disqualify_tournament_entry", "rankings.delete"
	if correction != nil {
		if err := correction.validate(); err != nil {
			return err
		}
		action, permission = "correct_tournament_rank", "rankings.write"
	}
	if input.Historical {
		action = "hide_historical_tournament_entry"
		if correction != nil {
			action = "correct_historical_tournament_rank"
		}
	}
	auditInput := struct {
		Character string `json:"character_id"`
		Revision  string `json:"revision"`
		*tournamentRankCorrection
	}{Character: character, Revision: input.Revision, tournamentRankCorrection: correction}
	_, err = recordOperatorChange(ctx, s, actor, permission, requestKey, action, tournament, input.Reason, auditInput, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, updateTournamentRank(ctx, tx, tournament, character, revision, correction, input.Historical)
	})
	return err
}

func updateTournamentRank(ctx context.Context, tx *sql.Tx, tournament, character string, revision int64,
	correction *tournamentRankCorrection, historical bool) error {
	// Keep the tournament lock before the entry lock, as on the scoring path.
	instance, err := scanTournament(tx.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1 FOR SHARE`, tournament))
	if err != nil {
		return err
	}
	if instance.CanceledAt != nil {
		return ErrTournamentCanceled
	}
	var attempts uint64
	var currentRevision int64
	var hidden, ranked bool
	err = tx.QueryRowContext(ctx, `SELECT attempts_used, COALESCE(historical_revision, revision), published_hidden, published_ranked
		FROM tournament_entries WHERE tournament_id = $1 AND character_id = $2 FOR UPDATE`, tournament, character).
		Scan(&attempts, &currentRevision, &hidden, &ranked)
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
		if _, err := requireOpenTournament(ctx, tx, instance); err != nil {
			return err
		}
	}
	if hidden {
		return ErrTournamentEntryDisqualified
	}
	if !ranked && (historical || correction != nil) {
		return ErrNotFound
	}
	var wins *string
	var score, secondary *int64
	if correction != nil {
		wins, score, secondary = correction.Wins, correction.Score, correction.Secondary
		if (wins != nil) != (instance.Scoring == TournamentWins) {
			return ErrInvalid
		}
		if wins != nil {
			value, err := parseTournamentWinCount(*wins)
			if err != nil || value > attempts {
				return ErrInvalid
			}
		}
	}
	hide := correction == nil
	if historical {
		// Publication corrections leave authority results and settlement intact.
		_, err = tx.ExecContext(ctx, `UPDATE tournament_entries SET historical_wins = COALESCE($1::text::numeric, historical_wins),
			historical_score = COALESCE($2, historical_score), historical_secondary_score = COALESCE($3, historical_secondary_score),
			historical_hidden = $4, historical_revision = COALESCE(historical_revision, revision) + 1
			WHERE tournament_id = $5 AND character_id = $6`, wins, score, secondary, hide, tournament, character)
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tournament_entries SET wins = COALESCE($1::text::numeric, wins),
		score = COALESCE($2, score), secondary_score = COALESCE($3, secondary_score),
		disqualified = $4, revision = revision + 1 WHERE tournament_id = $5 AND character_id = $6`,
		wins, score, secondary, hide, tournament, character)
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
			tournamentRankCorrection
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, a.store.changeOperatorTournamentRank(r.Context(), actor, r.Header.Get("Idempotency-Key"),
			r.PathValue("id"), r.PathValue("character"), input.operatorTournamentRankChange, &input.tournamentRankCorrection))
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
