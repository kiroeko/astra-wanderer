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

type TournamentSchedule struct {
	Mode       string    `json:"mode"`
	Name       string    `json:"name"`
	StartsAt   time.Time `json:"starts_at"`
	EndsAt     time.Time `json:"ends_at"`
	RewardGold int64     `json:"reward_gold"`
	RewardItem ItemStack `json:"reward_item"`
}

type Tournament struct {
	TournamentSchedule
	ID        string     `json:"id"`
	Winner    string     `json:"winner,omitempty"`
	SettledAt *time.Time `json:"settled_at,omitempty"`
}

const tournamentColumns = `id, mode_key, name, starts_at, ends_at, reward_gold, reward_item, reward_qty, COALESCE(winner_id, ''), settled_at`

func scanTournament(row rowScanner) (Tournament, error) {
	var t Tournament
	err := row.Scan(&t.ID, &t.Mode, &t.Name, &t.StartsAt, &t.EndsAt,
		&t.RewardGold, &t.RewardItem.Key, &t.RewardItem.Quantity, &t.Winner, &t.SettledAt)
	if isMissing(err) {
		return Tournament{}, ErrNotFound
	}
	return t, err
}

func (s *Store) createTournament(ctx context.Context, operator string, input TournamentSchedule) (Tournament, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.StartsAt = input.StartsAt.UTC().Truncate(time.Microsecond)
	input.EndsAt = input.EndsAt.UTC().Truncate(time.Microsecond)
	if !validKey(input.Mode, 64) || !validName(input.Name) || !input.StartsAt.Before(input.EndsAt) ||
		input.StartsAt.Year() < 1000 || input.EndsAt.Year() > 9999 || !input.EndsAt.After(time.Now()) ||
		input.RewardGold < 0 || input.RewardGold > 1_000_000 || input.RewardItem.Quantity < 0 || input.RewardItem.Quantity > 1_000_000 ||
		input.RewardItem.Quantity == 0 && input.RewardItem.Key != "" || input.RewardItem.Quantity > 0 && !validKey(input.RewardItem.Key, 64) ||
		input.RewardGold == 0 && input.RewardItem.Quantity == 0 {
		return Tournament{}, ErrInvalid
	}
	return withTx(ctx, s, func(tx *sql.Tx) (Tournament, error) {
		t := Tournament{ID: rand.Text(), TournamentSchedule: input}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tournaments (id, mode_key, name, starts_at, ends_at, reward_gold, reward_item, reward_qty)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, t.ID, t.Mode, t.Name, t.StartsAt, t.EndsAt, t.RewardGold, t.RewardItem.Key, t.RewardItem.Quantity); err != nil {
			return Tournament{}, duplicateRecord(err)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
			VALUES (?, 'create_tournament', ?, 'success', JSON_OBJECT('mode', ?, 'name', ?), UTC_TIMESTAMP(6))`, operator, t.ID, t.Mode, t.Name)
		return t, err
	})
}

func (s *Store) tournaments(ctx context.Context) ([]Tournament, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments ORDER BY starts_at DESC, id LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]Tournament, 0)
	for rows.Next() {
		t, err := scanTournament(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

func (s *Store) enterTournament(ctx context.Context, tournament, account, character string) error {
	if !validKey(tournament, 64) || !validKey(character, 64) {
		return ErrInvalid
	}
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return err
	}
	_, err := withTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		var open bool
		err := tx.QueryRowContext(ctx, `SELECT ends_at > UTC_TIMESTAMP(6) FROM tournaments WHERE id = ? FOR UPDATE`, tournament).Scan(&open)
		if isMissing(err) {
			return struct{}{}, ErrNotFound
		}
		if err != nil {
			return struct{}{}, err
		}
		if !open {
			return struct{}{}, ErrConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tournament_entries (tournament_id, character_id) VALUES (?, ?)
			ON DUPLICATE KEY UPDATE joined_at = joined_at`, tournament, character)
		return struct{}{}, err
	})
	return err
}

func (s *Store) tournamentBoard(ctx context.Context, tournament string) ([]LeaderboardEntry, error) {
	if _, err := scanTournament(s.db.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = ?`, tournament)); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.character_id, c.name, e.wins FROM tournament_entries e
		JOIN characters c ON c.id = e.character_id WHERE e.tournament_id = ? ORDER BY e.wins DESC, e.character_id LIMIT 100`, tournament)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]LeaderboardEntry, 0)
	for rows.Next() {
		entry := LeaderboardEntry{Rank: uint64(len(entries) + 1)}
		if err := rows.Scan(&entry.Character, &entry.Name, &entry.Wins); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// Scoring and settlement both lock the tournament before its characters.
func eligibleTournaments(ctx context.Context, tx *sql.Tx, result Victory) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM tournaments WHERE mode_key = ? AND starts_at <= ? AND ends_at > ?
		AND settled_at IS NULL ORDER BY id FOR SHARE`, result.Mode, result.OccurredAt, result.OccurredAt)
	if err != nil {
		return nil, err
	}
	return readTournamentIDs(rows)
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

func tournamentWin(ctx context.Context, tx *sql.Tx, tournament, character string, occurred time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE tournament_entries SET wins = wins + 1 WHERE tournament_id = ? AND character_id = ?
		AND joined_at <= ?`, tournament, character, occurred)
	return err
}

func (s *Store) settleTournaments(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM tournaments WHERE settled_at IS NULL AND ends_at <= UTC_TIMESTAMP(6) - INTERVAL 5 SECOND
		ORDER BY ends_at, id LIMIT 16`)
	if err != nil {
		return err
	}
	ids, err := readTournamentIDs(rows)
	if err != nil {
		return err
	}
	for _, id := range ids {
		err = errors.Join(err, s.settleTournament(ctx, id))
	}
	return err
}

func (s *Store) settleTournament(ctx context.Context, id string) error {
	_, err := withTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		t, err := scanTournament(tx.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = ?
			AND ends_at <= UTC_TIMESTAMP(6) - INTERVAL 5 SECOND FOR UPDATE`, id))
		if err != nil || t.SettledAt != nil {
			return struct{}{}, err
		}
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM reward_outbox WHERE mode_key = ? AND occurred_at >= ? AND occurred_at < ?)`,
			t.Mode, t.StartsAt, t.EndsAt).Scan(&pending); err != nil || pending {
			return struct{}{}, err
		}
		var winner string
		err = tx.QueryRowContext(ctx, `SELECT character_id FROM tournament_entries WHERE tournament_id = ? AND wins > 0
			ORDER BY wins DESC, character_id LIMIT 1`, id).Scan(&winner)
		if err != nil && !isMissing(err) {
			return struct{}{}, err
		}
		if winner != "" {
			if err := payTournament(ctx, tx, t, winner); err != nil {
				return struct{}{}, err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE tournaments SET winner_id = NULLIF(?, ''), settled_at = UTC_TIMESTAMP(6) WHERE id = ?`, winner, id)
		return struct{}{}, err
	})
	return err
}

func payTournament(ctx context.Context, tx *sql.Tx, t Tournament, winner string) error {
	if err := lockCharacters(ctx, tx, []string{winner}); err != nil {
		return err
	}
	if err := addGold(ctx, tx, winner, t.RewardGold); err != nil {
		return err
	}
	if t.RewardItem.Quantity > 0 {
		if err := addItem(ctx, tx, winner, t.RewardItem); err != nil {
			return err
		}
	}
	if err := recordAssets(ctx, tx, winner, "tournament", t.ID, t.RewardGold, t.RewardItem); err != nil {
		return err
	}
	var account string
	if err := tx.QueryRowContext(ctx, `SELECT account_id FROM characters WHERE id = ?`, winner).Scan(&account); err != nil {
		return err
	}
	return notify(ctx, tx, account, "tournament/"+t.ID, "tournament_reward", map[string]any{
		"tournament_id": t.ID, "character_id": winner, "gold": t.RewardGold, "item": t.RewardItem,
	})
}

func (a *API) registerTournamentRoutes() {
	list := func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		tournaments, err := a.store.tournaments(r.Context())
		return respond(w, tournaments, err)
	}
	a.protect("GET /v1/tournaments", list)
	a.operator("GET /v1/admin/tournaments", Operator, list)
	a.protect("GET /v1/tournaments/{id}/leaderboard", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		entries, err := a.store.tournamentBoard(r.Context(), r.PathValue("id"))
		return respond(w, entries, err)
	})
	a.protect("POST /v1/tournaments/{id}/entries", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Character string `json:"character_id"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, a.store.enterTournament(r.Context(), r.PathValue("id"), user.ID, input.Character))
	})
	a.operator("POST /v1/admin/tournaments", Operator, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input TournamentSchedule
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		if !a.rooms.modes[input.Mode].Ranked {
			return ErrInvalid
		}
		created, err := a.store.createTournament(r.Context(), user.ID, input)
		return respond(w, created, err)
	})
}
