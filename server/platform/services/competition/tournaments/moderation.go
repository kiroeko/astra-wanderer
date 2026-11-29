package tournaments

import (
	"context"
	"database/sql"
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

type OperatorRank struct {
	*scoring.Value
	position         rankPosition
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

func (e OperatorRank) hidden() bool { return !e.Ranked }

type OperatorRankPage struct {
	Tournament         Instance       `json:"tournament"`
	Entries            []OperatorRank `json:"entries"`
	Editable           bool           `json:"editable"`
	HistoricalEditable bool           `json:"historical_editable"`
	NextCursor         string         `json:"next_cursor,omitempty"`
}

type tournamentRankPosition struct {
	hidden    bool
	position  rankPosition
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
	if len(parts) != 5 || parts[0] != tournament || (parts[1] != "true" && parts[1] != "false") || !keys.Valid(parts[4], 64) {
		return tournamentRankPosition{}, ErrInvalid
	}
	position, err := parseRankPosition(parts[2], parts[3])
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

func (s Repository) OperatorRanks(ctx context.Context, tournament, character, cursor string, limit int) (OperatorRankPage, error) {
	if !keys.Valid(tournament, 64) || character != "" && (!keys.Valid(character, 64) || cursor != "") || limit < 1 || limit > 100 {
		return OperatorRankPage{}, ErrInvalid
	}
	var after tournamentRankPosition
	if cursor != "" {
		var err error
		after, err = parseTournamentRankCursor(tournament, cursor)
		if err != nil {
			return OperatorRankPage{}, err
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return OperatorRankPage{}, err
	}
	defer tx.Rollback()
	instance, err := ReadTx(ctx, tx, tournament)
	if err != nil {
		return OperatorRankPage{}, err
	}
	entries, err := readOperatorTournamentRanks(ctx, tx, tournament, character, after, limit+1)
	if err != nil {
		return OperatorRankPage{}, err
	}
	if len(entries) > 0 && !entries[0].hidden() {
		rank := uint64(1)
		if cursor != "" || character != "" {
			first := entries[0]
			ahead, err := countRanksAhead(ctx, tx, tournament, first.position, first.Character)
			if err != nil {
				return OperatorRankPage{}, err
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
		return OperatorRankPage{}, err
	}
	page := OperatorRankPage{Tournament: instance, Entries: entries, Editable: editable,
		HistoricalEditable: instance.SettledAt != nil}
	if len(entries) > limit {
		page.Entries = entries[:limit]
		last := entries[limit-1]
		page.NextCursor = (tournamentRankPosition{hidden: last.hidden(), position: last.position, character: last.Character}).cursor(tournament)
	}
	return page, tx.Commit()
}

func tournamentRankEditable(ctx context.Context, tx *sql.Tx, instance Instance) (bool, error) {
	if instance.SettledAt != nil || instance.CanceledAt != nil {
		return false, nil
	}
	var editable bool
	err := tx.QueryRowContext(ctx, `SELECT statement_timestamp() >= $1 AND statement_timestamp() < $2`,
		instance.StartsAt, instance.EndsAt).Scan(&editable)
	return editable, err
}

func readOperatorTournamentRanks(ctx context.Context, tx *sql.Tx, tournament, character string, after tournamentRankPosition,
	limit int) ([]OperatorRank, error) {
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
	entries := make([]OperatorRank, 0, limit)
	for rows.Next() {
		var entry OperatorRank
		var score, secondary *int64
		if err := rows.Scan(&entry.Character, &entry.Name, &entry.Wins, &entry.AttemptsUsed, &entry.ExtraAttempts,
			&entry.Revision, &entry.Disqualified, &entry.HistoricalHidden, &entry.Ranked, &score, &secondary,
			&entry.position.primary, &entry.position.secondary); err != nil {
			return nil, err
		}
		entry.Value = scoring.OptionalValue(score, secondary)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

type RankCorrection struct {
	Wins      *string `json:"wins,omitempty"`
	Score     *int64  `json:"score,omitempty"`
	Secondary *int64  `json:"secondary_score,omitempty"`
}

func (c RankCorrection) validate() error {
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

func UpdateRankTx(ctx context.Context, tx *sql.Tx, tournament, character string, revision int64,
	correction *RankCorrection, historical bool) error {
	if !keys.Valid(tournament, 64) || !keys.Valid(character, 64) || revision < 1 {
		return ErrInvalid
	}
	if correction != nil {
		if err := correction.validate(); err != nil {
			return err
		}
	}
	// Keep the tournament lock before the entry lock, as on the scoring path.
	instance, err := LockTx(ctx, tx, tournament, true)
	if err != nil {
		return err
	}
	if instance.CanceledAt != nil {
		return ErrCanceled
	}
	var attempts uint64
	var currentRevision int64
	var hidden, ranked bool
	err = tx.QueryRowContext(ctx, `SELECT attempts_used, COALESCE(historical_revision, revision), published_hidden, published_ranked
		FROM tournament_entries WHERE tournament_id = $1 AND character_id = $2 FOR UPDATE`, tournament, character).
		Scan(&attempts, &currentRevision, &hidden, &ranked)
	if isMissing(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if historical != (instance.SettledAt != nil) || revision != currentRevision {
		return ErrConflict
	}
	if !historical {
		if _, err := RequireOpenTx(ctx, tx, instance); err != nil {
			return err
		}
	}
	if hidden {
		return ErrEntryDisqualified
	}
	if !ranked && (historical || correction != nil) {
		return ErrNotFound
	}
	var wins *string
	var score, secondary *int64
	if correction != nil {
		wins, score, secondary = correction.Wins, correction.Score, correction.Secondary
		if (wins != nil) != (instance.Scoring == Wins) {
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
