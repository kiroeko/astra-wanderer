package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"slices"
	"strconv"
	"strings"
)

const publicTournamentRanks = ` FROM tournament_entries e WHERE e.tournament_id = $1 AND NOT e.published_hidden`

// The negated score lets a row comparison and an ordered range scan share the
// mixed-direction ranking index. Keep the rank order semantically identical
// to the public board: descending wins, then ascending character ID.
const tournamentRankKey = `((-e.published_wins), e.character_id)`
const tournamentRankPivot = `(-($2::text::numeric), $3)`

type tournamentRankWindow struct {
	Ranks      []TournamentRank `json:"ranks"`
	PrevCursor string           `json:"prev_cursor,omitempty"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

type tournamentAroundCursor struct {
	direction string
	character string
	wins      uint64
}

func (c tournamentAroundCursor) encode(tournament, anchor string) string {
	value := strings.Join([]string{tournament, anchor, c.direction, c.character, strconv.FormatUint(c.wins, 10)}, ":")
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func parseTournamentAroundCursor(tournament, anchor, raw string) (tournamentAroundCursor, error) {
	if raw == "" {
		return tournamentAroundCursor{}, nil
	}
	const maxBytes = 3*64 + 20 + len("prev") + 4
	encoding := base64.RawURLEncoding.Strict()
	if len(raw) > encoding.EncodedLen(maxBytes) {
		return tournamentAroundCursor{}, ErrInvalid
	}
	value, err := encoding.DecodeString(raw)
	if err != nil || encoding.EncodeToString(value) != raw {
		return tournamentAroundCursor{}, ErrInvalid
	}
	parts := strings.Split(string(value), ":")
	if len(parts) != 5 || parts[0] != tournament || parts[1] != anchor ||
		(parts[2] != "prev" && parts[2] != "next") || !ValidKey(parts[3], 64) {
		return tournamentAroundCursor{}, ErrInvalid
	}
	wins, err := parseTournamentWinCount(parts[4])
	if err != nil {
		return tournamentAroundCursor{}, err
	}
	return tournamentAroundCursor{direction: parts[2], character: parts[3], wins: wins}, nil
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
		if IsMissing(err) || err == nil && boundary.Wins != position.wins {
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
	ahead, err := countTournamentRanksAhead(ctx, tx, tournament, strconv.FormatUint(first.Wins, 10), first.Character)
	if err != nil {
		return tournamentRankWindow{}, err
	}
	for index := range ranks {
		ranks[index].Rank = ahead + uint64(index) + 1
	}
	if ahead > 0 {
		page.PrevCursor = (tournamentAroundCursor{"prev", first.Character, first.Wins}).encode(tournament, character)
	}
	if moreAfter {
		last := ranks[len(ranks)-1]
		page.NextCursor = (tournamentAroundCursor{"next", last.Character, last.Wins}).encode(tournament, character)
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
			if IsMissing(err) || err == nil && entry.Wins != position.wins {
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
			page.NextCursor = (tournamentAroundCursor{"next", last.Character, last.Wins}).encode(tournament, "")
		}
		var ahead uint64
		if boundary != nil && len(page.Ranks) != 0 {
			first := page.Ranks[0]
			ahead, err = countTournamentRanksAhead(ctx, tx, tournament, strconv.FormatUint(first.Wins, 10), first.Character)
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

func countTournamentRanksAhead(ctx context.Context, tx *sql.Tx, tournament, wins, character string) (uint64, error) {
	// Each count is a contiguous range on tournament_public_rank. Splitting
	// scores from ties lets PostgreSQL count preceding rows from that index.
	var ahead uint64
	err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*)`+publicTournamentRanks+` AND e.published_wins > $2::text::numeric) +
		(SELECT COUNT(*)`+publicTournamentRanks+` AND e.published_wins = $2::text::numeric AND e.character_id < $3)`,
		tournament, wins, character).Scan(&ahead)
	return ahead, err
}

func tournamentRankAt(ctx context.Context, tx *sql.Tx, tournament, character string, maxAttempts uint32) (TournamentRank, error) {
	return scanTournamentRank(tx.QueryRowContext(ctx, `SELECT e.character_id, c.name, e.published_wins, e.attempts_used, e.extra_attempts
		FROM tournament_entries e JOIN characters c ON c.id = e.character_id
		WHERE e.tournament_id = $1 AND e.character_id = $2 AND NOT e.published_hidden`, tournament, character), maxAttempts)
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
		condition, pageSize = ` AND `+tournamentRankKey+operator+tournamentRankPivot, "$4"
		args = append(args, strconv.FormatUint(boundary.Wins, 10), boundary.Character)
	}
	rows, err := tx.QueryContext(ctx, `SELECT n.character_id, (SELECT name FROM characters WHERE id = n.character_id),
		n.published_wins, n.attempts_used, n.extra_attempts
		FROM (SELECT e.character_id, e.published_wins, e.attempts_used, e.extra_attempts`+publicTournamentRanks+condition+
		` ORDER BY (-e.published_wins)`+direction+", e.character_id"+direction+
		` LIMIT `+pageSize+`) n
		ORDER BY (-n.published_wins)`+direction+", n.character_id"+direction,
		append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]TournamentRank, 0, limit)
	for rows.Next() {
		entry, err := scanTournamentRank(rows, maxAttempts)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
