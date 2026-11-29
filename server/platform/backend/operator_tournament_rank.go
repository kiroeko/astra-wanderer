package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

type operatorTournamentRankChange struct {
	Revision   string `json:"revision"`
	Reason     string `json:"reason"`
	Historical bool   `json:"historical,omitempty"`
}

func (s *Store) changeOperatorTournamentRank(ctx context.Context, actor Identity, requestKey, tournament, character string,
	input operatorTournamentRankChange, correction *tournaments.RankCorrection) error {
	revision, err := strconv.ParseInt(input.Revision, 10, 64)
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) || err != nil || revision < 1 || input.Revision != strconv.FormatInt(revision, 10) {
		return ErrInvalid
	}
	action, permission := "disqualify_tournament_entry", "rankings.delete"
	if correction != nil {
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
		*tournaments.RankCorrection
	}{Character: character, Revision: input.Revision, RankCorrection: correction}
	_, err = recordOperatorChange(ctx, s, actor, permission, requestKey, action, tournament, input.Reason, auditInput, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, tournaments.UpdateRankTx(ctx, tx, tournament, character, revision, correction, input.Historical)
	})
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
		page, err := a.store.Tournaments.OperatorRanks(r.Context(), r.PathValue("id"), query.Get("character_id"), query.Get("after"), limit)
		return Respond(w, page, err)
	})
	a.operator("PUT "+ranks+"/{character}", "rankings.write", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		var input struct {
			operatorTournamentRankChange
			tournaments.RankCorrection
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		return emptyResponse(w, a.store.changeOperatorTournamentRank(r.Context(), actor, r.Header.Get("Idempotency-Key"),
			r.PathValue("id"), r.PathValue("character"), input.operatorTournamentRankChange, &input.RankCorrection))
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
