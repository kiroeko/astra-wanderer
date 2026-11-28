package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

func recordOperatorRankChange[T any](ctx context.Context, s *Store, actor Identity, requestKey, action, target, reason string,
	input any, change func(*sql.Tx) (T, error)) (T, error) {
	var empty T
	reason = strings.TrimSpace(reason)
	if !ValidKey(requestKey, 96) || reason == "" || !utf8.ValidString(reason) ||
		utf8.RuneCountInString(reason) > 160 || strings.ContainsRune(reason, '\x00') {
		return empty, ErrInvalid
	}
	payload, err := json.Marshal(struct {
		Action string
		Target string
		Reason string
		Change any
	}{action, target, reason, input})
	if err != nil {
		return empty, err
	}
	hash := sha256.Sum256(payload)
	return InTx(ctx, s, func(tx *sql.Tx) (T, error) {
		if err := requireGrantAdmin(ctx, tx, actor.ID); err != nil {
			return empty, err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO operator_rank_receipts (actor_id, request_key, payload_hash)
			VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, actor.ID, requestKey, hash[:])
		if err != nil {
			return empty, err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return empty, err
		}
		if inserted == 0 {
			var priorHash, response []byte
			if err := tx.QueryRowContext(ctx, `SELECT payload_hash, response_data FROM operator_rank_receipts
				WHERE actor_id = $1 AND request_key = $2`, actor.ID, requestKey).Scan(&priorHash, &response); err != nil {
				return empty, err
			}
			if !bytes.Equal(hash[:], priorHash) {
				return empty, ErrConflict
			}
			var previous T
			err := json.Unmarshal(response, &previous)
			return previous, err
		}
		updated, err := change(tx)
		if err != nil {
			return empty, err
		}
		if err := writeCompletedAudit(ctx, tx, actor.ID, action, target, struct {
			Reason     string `json:"reason"`
			RequestKey string `json:"request_key"`
			Change     any    `json:"change"`
		}{reason, requestKey, input}); err != nil {
			return empty, err
		}
		response, err := json.Marshal(updated)
		if err != nil {
			return empty, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE operator_rank_receipts SET response_data = $3
			WHERE actor_id = $1 AND request_key = $2`, actor.ID, requestKey, response)
		return updated, err
	})
}

type operatorTournamentDirectory struct {
	Tournaments []Tournament `json:"tournaments"`
	NextCursor  string       `json:"next_cursor,omitempty"`
}

func (a *API) registerOperatorRankingRoutes() {
	a.registerOperatorScoreboardRoutes()
	a.registerOperatorTournamentRankRoutes()
	a.operator("GET /v1/admin/rankings/tournaments", "rankings.read", a.operatorTournamentDirectory)
}

func (a *API) operatorTournamentDirectory(w http.ResponseWriter, r *http.Request, _ Identity) error {
	limit, err := leaderboardLimit(r, 32)
	if err != nil || limit < 1 || limit > 100 {
		return ErrInvalid
	}
	page, err := a.store.listOperatorTournaments(r.Context(), r.URL.Query().Get("after"), limit)
	return Respond(w, page, err)
}

func (s *Store) listOperatorTournaments(ctx context.Context, after string, limit int) (operatorTournamentDirectory, error) {
	query := `SELECT ` + tournamentColumns + ` FROM tournaments`
	args := []any{limit + 1}
	if after != "" {
		if len(after) > 128 {
			return operatorTournamentDirectory{}, ErrInvalid
		}
		data, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil {
			return operatorTournamentDirectory{}, ErrInvalid
		}
		rawTime, id, found := strings.Cut(string(data), "/")
		startsAt, timeErr := time.Parse(time.RFC3339Nano, rawTime)
		if !found || timeErr != nil || !ValidKey(id, 64) {
			return operatorTournamentDirectory{}, ErrInvalid
		}
		query += ` WHERE (starts_at, id) < ($2, $3)`
		args = append(args, startsAt, id)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY starts_at DESC, id DESC LIMIT $1`, args...)
	if err != nil {
		return operatorTournamentDirectory{}, err
	}
	defer rows.Close()
	page := operatorTournamentDirectory{Tournaments: make([]Tournament, 0, limit)}
	for rows.Next() {
		if len(page.Tournaments) == limit {
			last := page.Tournaments[limit-1]
			page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(last.StartsAt.UTC().Format(time.RFC3339Nano) + "/" + last.ID))
			break
		}
		instance, err := scanTournament(rows)
		if err != nil {
			return operatorTournamentDirectory{}, err
		}
		page.Tournaments = append(page.Tournaments, instance)
	}
	return page, rows.Err()
}
