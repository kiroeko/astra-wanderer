package tournaments

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

// Rank describes a player's absolute position in one tournament instance.
type Rank struct {
	Character string `json:"character_id"`
	Name      string `json:"name"`
	Wins      uint64 `json:"wins"`
	Rank      uint64 `json:"rank"`
	*scoring.Value
	position rankPosition
	Allowance
}

// FinalRanksTx reads authority scores, which remain unchanged by historical
// moderation. The caller provides the transaction for the settled instance.
func FinalRanksTx(ctx context.Context, tx *sql.Tx, tournament string, maxAttempts uint32, limit int) ([]Rank, error) {
	if limit < 1 || limit > 100 {
		return nil, ErrInvalid
	}
	// Lifecycle deliveries may run after the operator edits the public board.
	rows, err := tx.QueryContext(ctx, `SELECT e.character_id, c.name, e.wins, e.attempts_used, e.extra_attempts,
		e.score, e.secondary_score, e.rank_primary::text, e.rank_secondary
		FROM tournament_entries e JOIN characters c ON c.id = e.character_id WHERE e.tournament_id = $1 AND e.ranked
		ORDER BY e.rank_primary, e.rank_secondary, e.character_id LIMIT $2`, tournament, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]Rank, 0)
	for rows.Next() {
		entry, err := scanRankRow(rows, maxAttempts, false)
		if err != nil {
			return nil, err
		}
		entry.Rank = uint64(len(entries) + 1)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func scanRankRow(row rowScanner, maxAttempts uint32, withRank bool) (Rank, error) {
	var entry Rank
	var score, secondary *int64
	fields := []any{&entry.Character, &entry.Name, &entry.Wins, &entry.AttemptsUsed, &entry.ExtraAttempts,
		&score, &secondary, &entry.position.primary, &entry.position.secondary}
	if withRank {
		fields = append(fields, &entry.Rank)
	}
	err := row.Scan(fields...)
	entry.Value = scoring.OptionalValue(score, secondary)
	entry.MaxAttempts = AttemptLimit(maxAttempts, entry.ExtraAttempts)
	return entry, err
}

// LookupRanks reads the public ranks of the supplied characters in one tournament.
func (s Repository) LookupRanks(ctx context.Context, tournament string, characters []string) ([]Rank, error) {
	if !keys.Valid(tournament, 64) || len(characters) == 0 || len(characters) > 64 {
		return nil, ErrInvalid
	}
	for _, character := range characters {
		if !keys.Valid(character, 64) {
			return nil, ErrInvalid
		}
	}
	return readRankSnapshot(ctx, s, tournament, func(tx *sql.Tx, maxAttempts uint32) ([]Rank, error) {
		rows, err := tx.QueryContext(ctx, `WITH boundary AS (
			SELECT `+publicRankKeys+publicRanks+` AND e.character_id = ANY($2::varchar[])
			ORDER BY e.published_primary DESC, e.published_secondary DESC, e.character_id DESC LIMIT 1
		), ranked AS (
			SELECT e.character_id, e.published_wins, e.attempts_used, e.extra_attempts,
			COALESCE(e.historical_score, e.score) AS score, COALESCE(e.historical_secondary_score, e.secondary_score) AS secondary_score,
			e.published_primary, e.published_secondary,
			row_number() OVER (ORDER BY `+publicRankKeys+`) AS place`+publicRanks+`
			AND `+tournamentRankKey+` <= (SELECT published_primary, published_secondary, character_id FROM boundary)
		) SELECT ranked.character_id, c.name, ranked.published_wins, ranked.attempts_used, ranked.extra_attempts,
			ranked.score, ranked.secondary_score, ranked.published_primary::text, ranked.published_secondary, ranked.place
		FROM ranked JOIN characters c ON c.id = ranked.character_id
		WHERE ranked.character_id = ANY($2::varchar[]) ORDER BY ranked.place`, tournament, characters)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		entries := make([]Rank, 0, len(characters))
		for rows.Next() {
			entry, err := scanRankRow(rows, maxAttempts, true)
			if err != nil {
				return nil, err
			}
			entries = append(entries, entry)
		}
		return entries, rows.Err()
	})
}
