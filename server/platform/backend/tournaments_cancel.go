package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

const tournamentCancelAction = "cancel_tournament"

// CancelTournament stops an unsettled instance. Repeating a trusted command
// returns the recorded cancellation and writes no second audit event.
func (s *Store) CancelTournament(ctx context.Context, tournament, reason string) (tournaments.Cancellation, error) {
	reason = strings.TrimSpace(reason)
	if !ValidKey(tournament, 64) || !validOperatorReason(reason) {
		return tournaments.Cancellation{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (tournaments.Cancellation, error) {
		receipt, changed, err := tournaments.CancelTx(ctx, tx, tournament)
		if err != nil || !changed {
			return receipt, err
		}
		return receipt, writeCompletedAudit(ctx, tx, "runtime", tournamentCancelAction, tournament, struct {
			Reason string `json:"reason"`
		}{reason})
	})
}

func (a *API) registerTournamentCancellationRoute() {
	const permission = "tournaments.write"
	a.operator("POST /v1/admin/tournaments/{id}/cancel", permission, func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		tournament := r.PathValue("id")
		if !ValidKey(tournament, 64) {
			return ErrInvalid
		}
		var input struct {
			Reason string `json:"reason"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		ctx := r.Context()
		receipt, err := recordOperatorChange(ctx, a.store, actor, permission, r.Header.Get("Idempotency-Key"),
			tournamentCancelAction, tournament, input.Reason, nil, func(tx *sql.Tx) (tournaments.Cancellation, error) {
				receipt, changed, err := tournaments.CancelTx(ctx, tx, tournament)
				if err == nil && !changed {
					return tournaments.Cancellation{}, tournaments.ErrCanceled
				}
				return receipt, err
			})
		return Respond(w, receipt, err)
	})
}
