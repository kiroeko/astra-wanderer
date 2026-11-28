package backend

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"time"
)

type operatorTournamentDirectory struct {
	Tournaments []Tournament `json:"tournaments"`
	NextCursor  string       `json:"next_cursor,omitempty"`
}

func (a *API) registerOperatorRankingRoutes() {
	a.registerOperatorScoreboardRoutes()
	a.registerOperatorModeWinsRoutes()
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
