package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

var errMatchConfirmationExpired = &HTTPError{Status: http.StatusGone, Code: "confirmation_expired"}

// DecideConfirmation records a game account's decision on its exact ticket
// and proposed batch. A party ticket still requires every member's consent.
func (m *Matchmaker) DecideConfirmation(ctx context.Context, account, id, batch string, accept bool, selection json.RawMessage) (matchmaking.Status, error) {
	if !ValidKey(account, 64) || !ValidKey(id, 64) || !ValidKey(batch, 64) || !accept && len(selection) != 0 {
		return matchmaking.Status{}, ErrInvalid
	}
	var status matchmaking.Status
	var readyMode string
	err := m.coordinate(ctx, 1, func() error {
		ticket, slot, err := m.queue().TicketFor(ctx, account)
		if err != nil {
			return err
		}
		if ticket == nil || ticket.ID != id || ticket.Batch != batch || !ticket.ConfirmUntil.Valid {
			return ErrNotFound
		}
		mode := m.rooms.modes[ticket.Data.Request.Mode]
		if len(selection) != 0 && mode.ConfirmMatchMember == nil {
			return ErrInvalid
		}
		if ticket.State != "confirming" {
			if accept && ticket.Confirmation.Confirmed ||
				!accept && ticket.Data.ConfirmationFailure == matchmaking.ConfirmationDeclined && ticket.Data.DeclinedBy == account {
				// A repeated decision cannot run placement or write another vote.
				status, err = m.Current(ctx, account)
				return err
			}
			if ticket.Data.ConfirmationFailure == matchmaking.ConfirmationTimeout {
				return errMatchConfirmationExpired
			}
			return ErrConflict
		}
		if !mode.activityOpenAt(time.Now()) {
			return ErrActivityClosed
		}
		if !ticket.ConfirmationOpen {
			return m.rejectExpiredConfirmation(ctx, batch)
		}
		if !accept && mode.Matchmaking.ReversibleConfirmation {
			if ticket.Confirmation.Confirmed {
				if err := m.queue().WithdrawConfirmation(ctx, account, ticket); err != nil {
					if errors.Is(err, matchmaking.ErrConfirmationExpired) {
						return m.rejectExpiredConfirmation(ctx, batch)
					}
					return err
				}
			}
			status, err = m.Current(ctx, account)
			return err
		}
		if ticket.Confirmation.Confirmed {
			if !accept {
				return ErrConflict
			}
			status = ticket.Status(slot)
			return nil
		}
		if !accept {
			if err := m.queue().ResolveConfirmation(ctx, batch, id, account, false); err != nil {
				return err
			}
		} else {
			var prepare func(*sql.Tx) (json.RawMessage, error)
			if confirm := mode.ConfirmMatchMember; confirm != nil {
				prepare = func(tx *sql.Tx) (json.RawMessage, error) { return confirm(ctx, tx, account, selection) }
			}
			ready, err := m.queue().AgreeConfirmation(ctx, account, ticket, prepare)
			if errors.Is(err, matchmaking.ErrConfirmationExpired) {
				return m.rejectExpiredConfirmation(ctx, batch)
			}
			if err != nil {
				return err
			}
			if ready {
				readyMode = ticket.Data.Request.Mode
			}
		}
		status, err = m.Current(ctx, account)
		return err
	})
	if err != nil {
		return status, err
	}
	if mode, found := m.rooms.modes[readyMode]; found && m.matchesInline() {
		if err := m.inlineMatch(ctx, mode, batch, time.Time{}); err != nil {
			m.logger.Warn("Confirmed match placement delayed", "error", err)
		}
		status, err = m.Current(ctx, account)
	}
	if readyMode != "" || status.State == "queued" {
		m.requestSweep()
	}
	return status, err
}

func (m *Matchmaker) rejectExpiredConfirmation(ctx context.Context, batch string) error {
	if err := m.queue().ResolveConfirmation(ctx, batch, "", "", false); err != nil {
		return err
	}
	return errMatchConfirmationExpired
}
