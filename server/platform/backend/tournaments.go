package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

type TournamentScoringKind string

const (
	TournamentWins   TournamentScoringKind = "wins"
	TournamentScores TournamentScoringKind = "score"
)

// TournamentScoring fixes the scoring policy for one scheduled instance or series.
type TournamentScoring struct {
	Scoring TournamentScoringKind `json:"scoring"`
	Order   ScoreboardOrder       `json:"sort_order"`
	Rule    ScoreboardRule        `json:"score_rule"`
}

func (scoring TournamentScoring) normalize() (TournamentScoring, error) {
	switch scoring.Scoring {
	case "", TournamentWins:
		if scoring.Order != "" && scoring.Order != ScoreDescending ||
			scoring.Rule != "" && scoring.Rule != ScoreIncrement {
			return TournamentScoring{}, ErrInvalid
		}
		return TournamentScoring{Scoring: TournamentWins, Order: ScoreDescending, Rule: ScoreIncrement}, nil
	case TournamentScores:
		var err error
		scoring.Order, scoring.Rule, err = normalizeScorePolicy(scoring.Order, scoring.Rule)
		return scoring, err
	default:
		return TournamentScoring{}, ErrInvalid
	}
}

type TournamentSchedule struct {
	TournamentScoring
	Mode        string    `json:"mode"`
	Name        string    `json:"name"`
	StartsAt    time.Time `json:"starts_at"`
	EndsAt      time.Time `json:"ends_at"`
	RewardGold  int64     `json:"reward_gold"`
	RewardItem  ItemStack `json:"reward_item"`
	MaxEntrants uint32    `json:"max_entrants"`
	MaxAttempts uint32    `json:"max_attempts"`
}

type Tournament struct {
	TournamentSchedule
	ID           string     `json:"id"`
	SeriesID     string     `json:"series_id,omitempty"`
	Winner       string     `json:"winner,omitempty"`
	SettledAt    *time.Time `json:"settled_at,omitempty"`
	CanceledAt   *time.Time `json:"canceled_at,omitempty"`
	EntrantCount uint64     `json:"entrant_count"`
}

const tournamentColumns = `id, mode_key, name, starts_at, ends_at, reward_gold, reward_item, reward_qty,
	COALESCE(series_id, ''), COALESCE(winner_id, ''), settled_at, canceled_at, max_entrants, max_attempts, entrant_count, scoring, sort_order, score_rule`

func scanTournament(row rowScanner) (Tournament, error) {
	var t Tournament
	err := row.Scan(&t.ID, &t.Mode, &t.Name, &t.StartsAt, &t.EndsAt,
		&t.RewardGold, &t.RewardItem.Key, &t.RewardItem.Quantity, &t.SeriesID, &t.Winner, &t.SettledAt, &t.CanceledAt,
		&t.MaxEntrants, &t.MaxAttempts, &t.EntrantCount,
		&t.Scoring, &t.Order, &t.Rule)
	if IsMissing(err) {
		return Tournament{}, ErrNotFound
	}
	return t, err
}

func (s *Store) createTournament(ctx context.Context, operator string, input TournamentSchedule) (Tournament, error) {
	var err error
	input.TournamentScoring, err = input.TournamentScoring.normalize()
	if err != nil {
		return Tournament{}, err
	}
	input.Name = strings.TrimSpace(input.Name)
	input.StartsAt = input.StartsAt.UTC().Truncate(time.Microsecond)
	input.EndsAt = input.EndsAt.UTC().Truncate(time.Microsecond)
	if !ValidKey(input.Mode, 64) || !validName(input.Name) || !input.StartsAt.Before(input.EndsAt) ||
		input.StartsAt.Year() < 1000 || input.EndsAt.Year() > 9999 || !input.EndsAt.After(time.Now()) ||
		!validTournamentReward(input.RewardGold, input.RewardItem) {
		return Tournament{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Tournament, error) {
		t := Tournament{ID: rand.Text(), TournamentSchedule: input}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tournaments
			(id, mode_key, name, starts_at, ends_at, reward_gold, reward_item, reward_qty, max_entrants, max_attempts, scoring, sort_order, score_rule)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`, t.ID, t.Mode, t.Name, t.StartsAt, t.EndsAt,
			t.RewardGold, t.RewardItem.Key, t.RewardItem.Quantity, t.MaxEntrants, t.MaxAttempts, t.Scoring, t.Order, t.Rule); err != nil {
			return Tournament{}, DuplicateRecord(err)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
			VALUES ($1, 'create_tournament', $2, 'success', jsonb_build_object('mode', $3::text, 'name', $4::text), statement_timestamp())`, operator, t.ID, t.Mode, t.Name)
		return t, err
	})
}

func validTournamentReward(gold int64, item ItemStack) bool {
	return gold >= 0 && gold <= 1_000_000 && item.Quantity >= 0 && item.Quantity <= 1_000_000 &&
		(item.Quantity == 0 && item.Key == "" || item.Quantity > 0 && ValidKey(item.Key, 64)) &&
		(gold > 0 || item.Quantity > 0)
}

func (s *Store) enterTournament(ctx context.Context, tournament, account, character string) error {
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) {
		return ErrInvalid
	}
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return err
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		instance, err := scanTournament(tx.QueryRowContext(ctx, `SELECT `+tournamentColumns+`
			FROM tournaments WHERE id = $1 FOR UPDATE`, tournament))
		if err != nil {
			return struct{}{}, err
		}
		if instance.CanceledAt != nil {
			return struct{}{}, ErrTournamentCanceled
		}
		var now time.Time
		if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
			return struct{}{}, err
		}
		if !now.Before(instance.EndsAt) || instance.SeriesID != "" && now.Before(instance.StartsAt) {
			return struct{}{}, ErrConflict
		}
		var disqualified bool
		err = tx.QueryRowContext(ctx, `SELECT disqualified FROM tournament_entries WHERE tournament_id = $1 AND character_id = $2`,
			tournament, character).Scan(&disqualified)
		if err == nil && disqualified {
			return struct{}{}, ErrTournamentEntryDisqualified
		}
		if !IsMissing(err) {
			return struct{}{}, err
		}
		if instance.MaxEntrants != 0 && instance.EntrantCount >= uint64(instance.MaxEntrants) {
			return struct{}{}, ErrTournamentFull
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tournament_entries (tournament_id, character_id, joined_at, scoring, sort_order)
			VALUES ($1, $2, $3, $4, $5)`, tournament, character, now, instance.Scoring, instance.Order); err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE tournaments SET entrant_count = entrant_count + 1 WHERE id = $1`, tournament)
		return struct{}{}, err
	})
	return err
}

func tournamentRanks(ctx context.Context, reader economyReader, tournament string, maxAttempts uint32, limit int) ([]TournamentRank, error) {
	// Lifecycle deliveries may run after the operator edits the public board.
	rows, err := reader.QueryContext(ctx, `SELECT e.character_id, c.name, e.wins, e.attempts_used, e.extra_attempts,
		e.score, e.secondary_score, e.rank_primary::text, e.rank_secondary
		FROM tournament_entries e JOIN characters c ON c.id = e.character_id WHERE e.tournament_id = $1 AND e.ranked
		ORDER BY e.rank_primary, e.rank_secondary, e.character_id LIMIT $2`, tournament, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]TournamentRank, 0)
	for rows.Next() {
		entry, err := scanTournamentRank(rows, maxAttempts, false)
		if err != nil {
			return nil, err
		}
		entry.Rank = uint64(len(entries) + 1)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func scanTournamentRank(row rowScanner, maxAttempts uint32, withRank bool) (TournamentRank, error) {
	var entry TournamentRank
	var score, secondary *int64
	fields := []any{&entry.Character, &entry.Name, &entry.Wins, &entry.AttemptsUsed, &entry.ExtraAttempts,
		&score, &secondary, &entry.position.primary, &entry.position.secondary}
	if withRank {
		fields = append(fields, &entry.Rank)
	}
	err := row.Scan(fields...)
	entry.ScoreValue = scorePair(score, secondary)
	entry.MaxAttempts = attemptLimit(maxAttempts, entry.ExtraAttempts)
	return entry, err
}

// Scoring and settlement both lock the tournament before its characters.
func eligibleTournaments(ctx context.Context, tx *sql.Tx, mode string, occurredAt time.Time) ([]tournamentAttemptTarget, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, max_attempts FROM tournaments WHERE mode_key = $1 AND starts_at <= $2 AND ends_at > $3
		AND scoring = 'wins' AND settled_at IS NULL AND canceled_at IS NULL ORDER BY id FOR SHARE`, mode, occurredAt, occurredAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []tournamentAttemptTarget
	for rows.Next() {
		var target tournamentAttemptTarget
		if err := rows.Scan(&target.id, &target.maxAttempts); err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, rows.Err()
}

func readTournamentIDs(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) settleTournaments(ctx context.Context) error {
	materialization := s.materializeDueTournamentSeries(ctx)
	// Move due instances behind other eligible work before attempting a close.
	// A blocked dependency or interrupted worker releases its claim after the delay.
	rows, err := s.db.QueryContext(ctx, `WITH due AS (
		SELECT id FROM tournaments WHERE settled_at IS NULL AND canceled_at IS NULL
		AND ends_at <= statement_timestamp() - INTERVAL '5 seconds'
		AND COALESCE(settlement_retry_at, ends_at) <= statement_timestamp()
		ORDER BY COALESCE(settlement_retry_at, ends_at), id LIMIT 16 FOR UPDATE SKIP LOCKED
	) UPDATE tournaments t SET settlement_retry_at = statement_timestamp() + INTERVAL '5 seconds'
	FROM due WHERE t.id = due.id RETURNING t.id`)
	if err != nil {
		return errors.Join(materialization, err)
	}
	ids, err := readTournamentIDs(rows)
	if err != nil {
		return errors.Join(materialization, err)
	}
	for _, id := range ids {
		err = errors.Join(err, s.settleTournament(ctx, id))
	}
	return errors.Join(materialization, err, s.enqueueDueTournamentOpenings(ctx))
}

func (s *Store) settleTournament(ctx context.Context, id string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		t, err := scanTournament(tx.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1
			AND ends_at <= statement_timestamp() - INTERVAL '5 seconds' FOR UPDATE`, id))
		if err != nil || t.SettledAt != nil || t.CanceledAt != nil {
			return struct{}{}, err
		}
		if t.Scoring == TournamentWins {
			var pending bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM reward_outbox o
				LEFT JOIN room_reward_results r ON r.id = o.result_id WHERE o.mode_key = $1 AND o.count_win = TRUE
				AND o.occurred_at >= $2 AND o.occurred_at < $3 AND r.score_committed_at IS NULL)`,
				t.Mode, t.StartsAt, t.EndsAt).Scan(&pending); err != nil || pending {
				return struct{}{}, err
			}
		}
		var winner string
		err = tx.QueryRowContext(ctx, `SELECT character_id FROM tournament_entries WHERE tournament_id = $1 AND ranked
			AND (scoring = 'score' OR wins > 0) ORDER BY rank_primary, rank_secondary, character_id LIMIT 1`, id).Scan(&winner)
		if err != nil && !IsMissing(err) {
			return struct{}{}, err
		}
		if winner != "" {
			if err := payTournament(ctx, tx, t, winner); err != nil {
				return struct{}{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tournaments SET winner_id = NULLIF($1, ''), settled_at = statement_timestamp() WHERE id = $2`, winner, id); err != nil {
			return struct{}{}, err
		}
		if err := enqueueTournamentOpening(ctx, tx, t.ID, t.StartsAt); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, enqueueTournamentPhase(ctx, tx, t.ID, TournamentEnded, t.EndsAt)
	})
	return err
}

func payTournament(ctx context.Context, tx *sql.Tx, t Tournament, winner string) error {
	owners, err := lockEconomyCharacters(ctx, tx, []string{winner})
	if err != nil {
		return err
	}
	if t.RewardItem.Quantity > 0 {
		if err := AddItem(ctx, tx, winner, t.RewardItem); err != nil {
			return err
		}
	}
	if _, err := applyWalletAndRecord(ctx, tx, winner, "tournament", t.ID, goldWalletDelta(t.RewardGold), t.RewardItem); err != nil {
		return err
	}
	return notify(ctx, tx, owners[winner], "tournament/"+t.ID, "tournament_reward", map[string]any{
		"tournament_id": t.ID, "character_id": winner, "gold": t.RewardGold, "item": t.RewardItem,
	})
}

func (a *API) registerTournamentRoutes() {
	a.registerTournamentCancellationRoute()
	a.registerTournamentSeriesRoutes()
	a.registerTournamentAttemptRoutes()
	a.Protect("GET /v1/tournaments", a.listPlayerTournaments)
	a.operator("GET /v1/admin/tournaments", "tournaments.read", a.listOperatorTournaments)
	a.operator("GET /v1/admin/tournaments/{id}", "tournaments.read", a.getOperatorTournament)
	a.Protect("GET /v1/tournaments/{id}/leaderboard", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		limit, err := leaderboardLimit(r, 100)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("id")}
		page, err := runRankPageREST(a, r, user, "tournaments.ranks", scope, r.URL.Query().Get("cursor"), limit,
			func(ctx context.Context, projected PageHookInput) (TournamentRankPage, error) {
				return a.store.TournamentBoard(ctx, scope.Resource, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("POST /v1/tournaments/{id}/leaderboard/lookup", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		characters, err := readRankLookup(w, r)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("id")}
		page, err := runRankLookupREST(a, r, user, "tournaments.lookup", scope, characters,
			func(ctx context.Context, projected []string) (TournamentRankPage, error) {
				entries, err := a.store.LookupTournamentRanks(ctx, scope.Resource, projected)
				return TournamentRankPage{Ranks: entries}, err
			})
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/tournaments/{id}/leaderboard/around/{character}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		limit, err := leaderboardLimit(r, 11)
		if err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("id"), Character: r.PathValue("character")}
		page, err := runRankPageREST(a, r, user, "tournaments.around", scope, r.URL.Query().Get("cursor"), limit,
			func(ctx context.Context, projected PageHookInput) (TournamentRankPage, error) {
				return a.store.tournamentBoardAround(ctx, scope.Resource, scope.Character, projected.Cursor, projected.Limit)
			})
		return Respond(w, page, err)
	})
	a.Protect("POST /v1/tournaments/{id}/entries", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Character string `json:"character_id"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		scope := RankScopeHookInput{Resource: r.PathValue("id"), Character: input.Character}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "tournaments.join", scope,
			func(ctx context.Context, projected RankScopeHookInput) error {
				if projected != scope {
					return ErrInvalid
				}
				return a.store.enterTournament(ctx, scope.Resource, user.ID, scope.Character)
			}))
	})
	a.operator("POST /v1/admin/tournaments", "tournaments.write", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input TournamentSchedule
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		mode, exists := a.rooms.modes[input.Mode]
		if !exists || input.Scoring != TournamentScores && !mode.Ranked {
			return ErrInvalid
		}
		created, err := a.store.createTournament(r.Context(), user.ID, input)
		return Respond(w, created, err)
	})
}
