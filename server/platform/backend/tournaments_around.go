package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

const publicTournamentRanks = ` FROM tournament_entries e WHERE e.tournament_id = $1 AND e.published_ranked`
const publicTournamentRankKeys = `e.published_primary, e.published_secondary, e.character_id`
const tournamentRankKey = `(` + publicTournamentRankKeys + `)`
const tournamentRankPivot = `($2::text::numeric, $3::bigint, $4)`

// The primary rank key carries unsigned wins with a negative sign, or the
// normalized signed score. Text preserves exact values outside int64.
type tournamentScorePosition struct {
	primary   string
	secondary int64
}

func (p tournamentScorePosition) appendArgs(args []any, character string) []any {
	return append(args, p.primary, p.secondary, character)
}

func parseTournamentScorePosition(primary, secondary string) (tournamentScorePosition, error) {
	absolute := strings.TrimPrefix(primary, "-")
	score, err := strconv.ParseUint(absolute, 10, 64)
	if err != nil || strconv.FormatUint(score, 10) != absolute || primary == "-0" {
		return tournamentScorePosition{}, ErrInvalid
	}
	sub, err := strconv.ParseInt(secondary, 10, 64)
	if err != nil || !scoring.Valid(sub) || strconv.FormatInt(sub, 10) != secondary {
		return tournamentScorePosition{}, ErrInvalid
	}
	return tournamentScorePosition{primary: primary, secondary: sub}, nil
}

type tournamentRankWindow struct {
	Ranks      []TournamentRank `json:"ranks"`
	PrevCursor string           `json:"prev_cursor,omitempty"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

type tournamentAroundCursor struct {
	direction string
	character string
	position  tournamentScorePosition
}

func (c tournamentAroundCursor) encode(tournament, anchor string) string {
	value := strings.Join([]string{tournament, anchor, c.direction, c.character, c.position.primary, strconv.FormatInt(c.position.secondary, 10)}, ":")
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func parseTournamentAroundCursor(tournament, anchor, raw string) (tournamentAroundCursor, error) {
	if raw == "" {
		return tournamentAroundCursor{}, nil
	}
	const maxBytes = 3*64 + 21 + 17 + len("prev") + 5
	encoding := base64.RawURLEncoding.Strict()
	if len(raw) > encoding.EncodedLen(maxBytes) {
		return tournamentAroundCursor{}, ErrInvalid
	}
	value, err := encoding.DecodeString(raw)
	if err != nil || encoding.EncodeToString(value) != raw {
		return tournamentAroundCursor{}, ErrInvalid
	}
	parts := strings.Split(string(value), ":")
	if len(parts) != 6 || parts[0] != tournament || parts[1] != anchor ||
		(parts[2] != "prev" && parts[2] != "next") || !ValidKey(parts[3], 64) {
		return tournamentAroundCursor{}, ErrInvalid
	}
	position, err := parseTournamentScorePosition(parts[4], parts[5])
	if err != nil {
		return tournamentAroundCursor{}, err
	}
	return tournamentAroundCursor{direction: parts[2], character: parts[3], position: position}, nil
}

func (s *Store) tournamentBoardAround(ctx context.Context, tournament, character, cursor string, limit int) (tournamentRankWindow, error) {
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) || limit < 1 || limit > 100 {
		return tournamentRankWindow{}, ErrInvalid
	}
	position, err := parseTournamentAroundCursor(tournament, character, cursor)
	if err != nil {
		return tournamentRankWindow{}, err
	}
	return readTournamentBoard(ctx, s, tournament, func(tx *sql.Tx, maxAttempts uint32) (tournamentRankWindow, error) {
		return tournamentRanksAround(ctx, tx, tournament, character, maxAttempts, position, limit)
	})
}

func readTournamentBoard[T any](ctx context.Context, s *Store, tournament string, read func(*sql.Tx, uint32) (T, error)) (T, error) {
	var zero T
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	var maxAttempts uint32
	if err := tx.QueryRowContext(ctx, `SELECT max_attempts FROM tournaments WHERE id = $1`, tournament).Scan(&maxAttempts); err != nil {
		if IsMissing(err) {
			return zero, ErrNotFound
		}
		return zero, err
	}
	result, err := read(tx, maxAttempts)
	if err != nil {
		return zero, err
	}
	return result, tx.Commit()
}

func tournamentRanksAround(ctx context.Context, tx *sql.Tx, tournament, character string, maxAttempts uint32,
	position tournamentAroundCursor, limit int,
) (tournamentRankWindow, error) {
	anchor, err := tournamentRankAt(ctx, tx, tournament, character, maxAttempts)
	if IsMissing(err) {
		return tournamentRankWindow{Ranks: []TournamentRank{}}, nil
	}
	if err != nil {
		return tournamentRankWindow{}, err
	}
	var ranks []TournamentRank
	var moreAfter bool
	if position.direction != "" {
		boundary, err := tournamentRankAt(ctx, tx, tournament, position.character, maxAttempts)
		if IsMissing(err) || err == nil && boundary.position != position.position {
			return tournamentRankWindow{}, ErrInvalid
		}
		if err != nil {
			return tournamentRankWindow{}, err
		}
		previous := position.direction == "prev"
		ranks, err = tournamentRankNeighbors(ctx, tx, tournament, boundary, maxAttempts, limit+1, previous)
		if err != nil {
			return tournamentRankWindow{}, err
		}
		moreAfter = previous || len(ranks) > limit
		ranks = ranks[:min(len(ranks), limit)]
		if previous {
			slices.Reverse(ranks)
		}
	} else {
		ranks, moreAfter, err = centeredTournamentRanks(ctx, tx, tournament, anchor, maxAttempts, limit)
		if err != nil {
			return tournamentRankWindow{}, err
		}
	}
	page := tournamentRankWindow{Ranks: ranks}
	if len(ranks) == 0 {
		return page, nil
	}
	first := ranks[0]
	ahead, err := countTournamentRanksAhead(ctx, tx, tournament, first.position, first.Character)
	if err != nil {
		return tournamentRankWindow{}, err
	}
	for index := range ranks {
		ranks[index].Rank = ahead + uint64(index) + 1
	}
	if ahead > 0 {
		page.PrevCursor = (tournamentAroundCursor{"prev", first.Character, first.position}).encode(tournament, character)
	}
	if moreAfter {
		last := ranks[len(ranks)-1]
		page.NextCursor = (tournamentAroundCursor{"next", last.Character, last.position}).encode(tournament, character)
	}
	return page, nil
}

// TournamentBoard pages the publicly visible standings beginning at rank one.
func (s *Store) TournamentBoard(ctx context.Context, tournament, cursor string, limit int) (tournamentRankWindow, error) {
	if !ValidKey(tournament, 64) || limit < 1 || limit > 100 {
		return tournamentRankWindow{}, ErrInvalid
	}
	position, err := parseTournamentAroundCursor(tournament, "", cursor)
	if err != nil || position.direction == "prev" {
		return tournamentRankWindow{}, ErrInvalid
	}
	return readTournamentBoard(ctx, s, tournament, func(tx *sql.Tx, maxAttempts uint32) (tournamentRankWindow, error) {
		var boundary *TournamentRank
		if position.direction != "" {
			entry, err := tournamentRankAt(ctx, tx, tournament, position.character, maxAttempts)
			if IsMissing(err) || err == nil && entry.position != position.position {
				return tournamentRankWindow{}, ErrInvalid
			}
			if err != nil {
				return tournamentRankWindow{}, err
			}
			boundary = &entry
		}
		ranks, err := queryTournamentPublicRanks(ctx, tx, tournament, boundary, maxAttempts, limit+1, false)
		if err != nil {
			return tournamentRankWindow{}, err
		}
		page := tournamentRankWindow{Ranks: ranks}
		if len(ranks) > limit {
			last := ranks[limit-1]
			page.Ranks = ranks[:limit]
			page.NextCursor = (tournamentAroundCursor{"next", last.Character, last.position}).encode(tournament, "")
		}
		var ahead uint64
		if boundary != nil && len(page.Ranks) != 0 {
			first := page.Ranks[0]
			ahead, err = countTournamentRanksAhead(ctx, tx, tournament, first.position, first.Character)
			if err != nil {
				return tournamentRankWindow{}, err
			}
		}
		for index := range page.Ranks {
			page.Ranks[index].Rank = ahead + uint64(index) + 1
		}
		return page, nil
	})
}

func countTournamentRanksAhead(ctx context.Context, tx *sql.Tx, tournament string, position tournamentScorePosition, character string) (uint64, error) {
	var ahead uint64
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*)`+publicTournamentRanks+` AND `+tournamentRankKey+` < `+tournamentRankPivot,
		position.appendArgs([]any{tournament}, character)...).Scan(&ahead)
	return ahead, err
}

func tournamentRankAt(ctx context.Context, tx *sql.Tx, tournament, character string, maxAttempts uint32) (TournamentRank, error) {
	return scanTournamentRank(tx.QueryRowContext(ctx, `SELECT e.character_id, c.name, e.published_wins, e.attempts_used, e.extra_attempts,
		COALESCE(e.historical_score, e.score), COALESCE(e.historical_secondary_score, e.secondary_score),
		e.published_primary::text, e.published_secondary
		FROM tournament_entries e JOIN characters c ON c.id = e.character_id
		WHERE e.tournament_id = $1 AND e.character_id = $2 AND e.published_ranked`, tournament, character), maxAttempts, false)
}

func centeredTournamentRanks(ctx context.Context, tx *sql.Tx, tournament string, anchor TournamentRank,
	maxAttempts uint32, limit int,
) ([]TournamentRank, bool, error) {
	before, err := tournamentRankNeighbors(ctx, tx, tournament, anchor, maxAttempts, limit-1, true)
	if err != nil {
		return nil, false, err
	}
	after, err := tournamentRankNeighbors(ctx, tx, tournament, anchor, maxAttempts, limit, false)
	if err != nil {
		return nil, false, err
	}
	takeBefore := min((limit-1)/2, len(before))
	takeAfter := min(limit-1-takeBefore, len(after))
	takeBefore = min(limit-1-takeAfter, len(before))
	entries := make([]TournamentRank, 0, limit)
	entries = append(entries, before[:takeBefore]...)
	slices.Reverse(entries)
	entries = append(entries, anchor)
	entries = append(entries, after[:takeAfter]...)
	return entries, len(after) > takeAfter, nil
}

func tournamentRankNeighbors(ctx context.Context, tx *sql.Tx, tournament string, anchor TournamentRank,
	maxAttempts uint32, limit int, before bool,
) ([]TournamentRank, error) {
	if limit == 0 {
		return nil, nil
	}
	return queryTournamentPublicRanks(ctx, tx, tournament, &anchor, maxAttempts, limit, before)
}

func queryTournamentPublicRanks(ctx context.Context, tx *sql.Tx, tournament string, boundary *TournamentRank,
	maxAttempts uint32, limit int, before bool,
) ([]TournamentRank, error) {
	operator, direction := " > ", " ASC"
	if before {
		operator, direction = " < ", " DESC"
	}
	condition, pageSize := "", "$2"
	args := []any{tournament}
	if boundary != nil {
		condition, pageSize = ` AND `+tournamentRankKey+operator+tournamentRankPivot, "$5"
		args = boundary.position.appendArgs(args, boundary.Character)
	}
	order := ` ORDER BY e.published_primary` + direction + ", e.published_secondary" + direction + ", e.character_id" + direction
	rows, err := tx.QueryContext(ctx, `SELECT n.character_id, (SELECT name FROM characters WHERE id = n.character_id),
		n.published_wins, n.attempts_used, n.extra_attempts, n.score, n.secondary_score, n.published_primary::text, n.published_secondary
		FROM (SELECT e.character_id, e.published_wins, e.attempts_used, e.extra_attempts,
			COALESCE(e.historical_score, e.score) AS score, COALESCE(e.historical_secondary_score, e.secondary_score) AS secondary_score,
			e.published_primary, e.published_secondary`+publicTournamentRanks+condition+order+` LIMIT `+pageSize+`) n
		ORDER BY n.published_primary`+direction+", n.published_secondary"+direction+", n.character_id"+direction,
		append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]TournamentRank, 0, limit)
	for rows.Next() {
		entry, err := scanTournamentRank(rows, maxAttempts, false)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
