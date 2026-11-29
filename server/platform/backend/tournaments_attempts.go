package backend

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

type TournamentRank struct {
	LeaderboardEntry
	*scoring.Value
	position tournamentScorePosition
	tournaments.Allowance
}

func (s *Store) tournamentEntry(ctx context.Context, tournament, account, character string) (tournaments.Entry, error) {
	if !ValidKey(tournament, 64) || !ValidKey(character, 64) {
		return tournaments.Entry{}, ErrInvalid
	}
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return tournaments.Entry{}, err
	}
	return s.Tournaments.Entry(ctx, tournament, character)
}

func (a *API) registerTournamentAttemptRoutes() {
	a.Protect("GET /v1/tournaments/{id}/entries", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		entry, err := a.store.tournamentEntry(r.Context(), r.PathValue("id"), user.ID, r.URL.Query().Get("character_id"))
		return Respond(w, entry, err)
	})
	a.operator("POST /v1/admin/tournaments/{id}/attempts", "tournaments.write", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Character string `json:"character_id"`
			Request   string `json:"request_id"`
			Amount    uint32 `json:"amount"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		ctx, tournament := r.Context(), r.PathValue("id")
		allowance, err := InTx(ctx, a.store, func(tx *sql.Tx) (tournaments.Allowance, error) {
			grant, fresh, err := tournaments.GrantAttemptsTx(ctx, tx, tournament, input.Character, input.Request, input.Amount)
			if err != nil || !fresh {
				return grant, err
			}
			return grant, writeCompletedAudit(ctx, tx, user.ID, "grant_tournament_attempts", tournament, input)
		})
		return Respond(w, allowance, err)
	})
}
