package backend

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"
)

const tournamentCancelAction = "cancel_tournament"

var (
	ErrTournamentCanceled = &HTTPError{Status: http.StatusConflict, Code: "tournament_canceled", Message: "The tournament was canceled."}
	ErrTournamentSettled  = &HTTPError{Status: http.StatusConflict, Code: "tournament_settled", Message: "The tournament has settled."}
)

type TournamentCancellation struct {
	ID         string    `json:"id"`
	CanceledAt time.Time `json:"canceled_at"`
}

// CancelTournament stops an unsettled instance. Repeating a trusted command
// returns the recorded cancellation and writes no second audit event.
func (s *Store) CancelTournament(ctx context.Context, tournament, reason string) (TournamentCancellation, error) {
	reason = strings.TrimSpace(reason)
	if !ValidKey(tournament, 64) || !validOperatorReason(reason) {
		return TournamentCancellation{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (TournamentCancellation, error) {
		receipt, changed, err := cancelTournament(ctx, tx, tournament)
		if err != nil || !changed {
			return receipt, err
		}
		return receipt, writeCompletedAudit(ctx, tx, "runtime", tournamentCancelAction, tournament, struct {
			Reason string `json:"reason"`
		}{reason})
	})
}

func cancelTournament(ctx context.Context, tx *sql.Tx, tournament string) (TournamentCancellation, bool, error) {
	current, err := scanTournament(tx.QueryRowContext(ctx, `SELECT `+tournamentColumns+`
		FROM tournaments WHERE id = $1 FOR UPDATE`, tournament))
	if err != nil {
		return TournamentCancellation{}, false, err
	}
	if current.SettledAt != nil {
		return TournamentCancellation{}, false, ErrTournamentSettled
	}
	receipt := TournamentCancellation{ID: current.ID}
	if current.CanceledAt != nil {
		receipt.CanceledAt = *current.CanceledAt
		return receipt, false, nil
	}
	// Join, scoring and settlement lock this row first. The separate lifecycle
	// fence begins after the row lock so settlement does not wait on a callback
	// that needs that row while holding its own economy locks.
	if err := lockTournamentCancellation(ctx, tx, tournament, false); err != nil {
		return TournamentCancellation{}, false, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE tournaments SET canceled_at = statement_timestamp()
		WHERE id = $1 RETURNING canceled_at`, tournament).Scan(&receipt.CanceledAt)
	return receipt, err == nil, err
}

func lockTournamentCancellation(ctx context.Context, tx *sql.Tx, tournament string, shared bool) error {
	lock := "pg_advisory_xact_lock"
	if shared {
		lock = "pg_advisory_xact_lock_shared"
	}
	_, err := tx.ExecContext(ctx, "SELECT "+lock+"(hashtextextended($1, 0))", "astra:tournament-cancel:"+tournament)
	return err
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
			tournamentCancelAction, tournament, input.Reason, nil, func(tx *sql.Tx) (TournamentCancellation, error) {
				receipt, changed, err := cancelTournament(ctx, tx, tournament)
				if err == nil && !changed {
					return TournamentCancellation{}, ErrTournamentCanceled
				}
				return receipt, err
			})
		return Respond(w, receipt, err)
	})
}
