package backend

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

type MatchConfirmation struct {
	ID        string    `json:"id"`
	Deadline  time.Time `json:"deadline"`
	Players   int       `json:"players"`
	Accepted  int       `json:"accepted"`
	Confirmed bool      `json:"confirmed"`
}

const (
	confirmationDeclined = "confirmation_declined"
	confirmationTimeout  = "confirmation_timeout"
)

var errMatchConfirmationExpired = &HTTPError{Status: http.StatusGone, Code: "confirmation_expired"}

// DecideConfirmation records a game account's decision on its exact ticket
// and proposed batch. A party ticket still requires every member's consent.
func (m *Matchmaker) DecideConfirmation(ctx context.Context, account, id, batch string, accept bool) (MatchStatus, error) {
	if !ValidKey(account, 64) || !ValidKey(id, 64) || !ValidKey(batch, 64) {
		return MatchStatus{}, ErrInvalid
	}
	var status MatchStatus
	err := m.coordinate(ctx, 1, func() error {
		ticket, slot, err := m.ticketFor(ctx, account)
		if err != nil {
			return err
		}
		if ticket == nil || ticket.ID != id || ticket.Batch != batch || !ticket.ConfirmUntil.Valid {
			return ErrNotFound
		}
		if ticket.State != "confirming" {
			if accept && ticket.Confirmation.Confirmed ||
				!accept && ticket.Data.ConfirmationFailure == confirmationDeclined && ticket.Data.DeclinedBy == account {
				// A repeated decision cannot run placement or write another vote.
				status, err = m.Current(ctx, account)
				return err
			}
			if ticket.Data.ConfirmationFailure == confirmationTimeout {
				return errMatchConfirmationExpired
			}
			return ErrConflict
		}
		if !ticket.confirmationOpen {
			return m.rejectExpiredConfirmation(ctx, batch)
		}
		if ticket.Confirmation.Confirmed {
			if !accept {
				return ErrConflict
			}
			status = ticket.status(slot)
			return nil
		}
		if !accept {
			if err := m.resolveConfirmation(ctx, batch, id, account, false); err != nil {
				return err
			}
		} else {
			ready, err := m.agreeConfirmation(ctx, account, ticket)
			if errors.Is(err, errMatchConfirmationExpired) {
				return m.rejectExpiredConfirmation(ctx, batch)
			}
			if err != nil {
				return err
			}
			mode, found := m.rooms.modes[ticket.Data.Request.Mode]
			if ready && found && m.matchesInline() {
				tickets, err := m.candidates(ctx, mode.Key, batch)
				if err != nil {
					return err
				}
				if len(tickets) != 0 {
					if err := m.assign(ctx, tickets, mode.Options.Config.MaxPlayers); err != nil {
						m.logger.Warn("Confirmed match placement delayed", "error", err)
					}
				}
			}
		}
		status, err = m.Current(ctx, account)
		return err
	})
	if err == nil && status.State == "queued" {
		m.requestSweep()
	}
	return status, err
}

func (m *Matchmaker) rejectExpiredConfirmation(ctx context.Context, batch string) error {
	if err := m.resolveConfirmation(ctx, batch, "", "", false); err != nil {
		return err
	}
	return errMatchConfirmationExpired
}

func (m *Matchmaker) agreeConfirmation(ctx context.Context, account string, ticket *matchTicket) (bool, error) {
	return InTx(ctx, m.store, func(tx *sql.Tx) (bool, error) {
		updated, err := tx.ExecContext(ctx, `UPDATE match_ticket_members m SET confirmed_at = clock_timestamp()
			FROM match_tickets t WHERE t.id = m.ticket_id
			AND m.account_id = $1 AND m.ticket_id = $2 AND m.confirmed_at IS NULL AND t.batch_id = $3
			AND t.match_state = 'confirming' AND t.confirm_until > clock_timestamp()`, account, ticket.ID, ticket.Batch)
		if err := expectMatchChanges(updated, err, 1); err != nil {
			if errors.Is(err, ErrConflict) {
				return false, errMatchConfirmationExpired
			}
			return false, err
		}
		if err := publishMatchConfirmation(ctx, tx, ticket.Batch); err != nil {
			return false, err
		}
		var pending bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM match_tickets t
			JOIN match_ticket_members m ON m.ticket_id = t.id WHERE t.batch_id = $1
			AND t.match_state = 'confirming' AND m.confirmed_at IS NULL)`, ticket.Batch).Scan(&pending)
		if err != nil || pending {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = $1, retry_at = statement_timestamp(),
			payload = payload - 'confirmation_next_state'
			WHERE batch_id = $2 AND match_state = 'confirming'`, ticket.Data.ConfirmationNext, ticket.Batch)
		return err == nil, err
	})
}

func (m *Matchmaker) expireConfirmations(ctx context.Context) error {
	rows, err := m.store.db.QueryContext(ctx, `SELECT DISTINCT confirm_until, batch_id FROM match_tickets
		WHERE match_state = 'confirming' AND confirm_until <= statement_timestamp()
		ORDER BY confirm_until, batch_id LIMIT 16`)
	if err != nil {
		return err
	}
	defer rows.Close()
	batches := make([]string, 0, 16)
	for rows.Next() {
		var deadline time.Time
		var batch string
		if err := rows.Scan(&deadline, &batch); err != nil {
			return err
		}
		batches = append(batches, batch)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, batch := range batches {
		if err := m.resolveConfirmation(ctx, batch, "", "", false); err != nil {
			return err
		}
	}
	return nil
}

func (m *Matchmaker) resolveConfirmation(ctx context.Context, batch, decliningTicket, account string, remove bool) error {
	_, err := InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
		if err := publishMatchConfirmation(ctx, tx, batch); err != nil {
			return struct{}{}, err
		}
		switch {
		case decliningTicket == "":
			// A party waits or fails as a unit. Only tickets whose every
			// member accepted the prior proposal are eligible to requeue.
			if _, err := tx.ExecContext(ctx, `UPDATE match_tickets t SET match_state = 'failed',
				payload = (t.payload - 'confirmation_next_state') || jsonb_build_object('confirmation_failure', $1::text)
				WHERE t.batch_id = $2 AND t.match_state = 'confirming'
				AND EXISTS (SELECT 1 FROM match_ticket_members m WHERE m.ticket_id = t.id AND m.confirmed_at IS NULL)`,
				confirmationTimeout, batch); err != nil {
				return struct{}{}, err
			}
		case remove:
			deleted, err := tx.ExecContext(ctx, `DELETE FROM match_tickets
				WHERE id = $1 AND batch_id = $2 AND match_state = 'confirming'`, decliningTicket, batch)
			if err := expectMatchChanges(deleted, err, 1); err != nil {
				return struct{}{}, err
			}
		default:
			updated, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'failed',
				payload = (payload - 'confirmation_next_state') ||
					jsonb_build_object('confirmation_failure', $1::text, 'confirmation_declined_by', $2::text)
				WHERE id = $3 AND batch_id = $4 AND match_state = 'confirming'`,
				confirmationDeclined, account, decliningTicket, batch)
			if err := expectMatchChanges(updated, err, 1); err != nil {
				return struct{}{}, err
			}
		}
		if err := resetConfirmationVotes(ctx, tx, batch, "confirming"); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'queued', batch_id = NULL,
			payload = payload - 'confirmation_next_state',
			confirm_until = NULL, retry_at = statement_timestamp() WHERE batch_id = $1 AND match_state = 'confirming'`, batch)
		return struct{}{}, err
	})
	return err
}

func resetConfirmationVotes(ctx context.Context, tx *sql.Tx, batch, state string) error {
	_, err := tx.ExecContext(ctx, `UPDATE match_ticket_members m SET confirmed_at = NULL
		FROM match_tickets t WHERE t.id = m.ticket_id AND t.batch_id = $1
		AND t.match_state = $2 AND m.confirmed_at IS NOT NULL`, batch, state)
	return err
}

func publishMatchConfirmation(ctx context.Context, tx *sql.Tx, batch string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO live_topics (topic)
		SELECT CONCAT('match:', m.account_id) FROM match_tickets t JOIN match_ticket_members m ON m.ticket_id = t.id
		WHERE t.batch_id = $1 AND t.match_state = 'confirming' ORDER BY m.account_id
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, batch)
	return err
}
