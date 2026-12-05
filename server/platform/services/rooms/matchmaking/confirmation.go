package matchmaking

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

func (r Repository) AgreeConfirmation(ctx context.Context, account string, ticket *Ticket, prepare func(*sql.Tx) (json.RawMessage, error)) (bool, error) {
	return inTx(ctx, r, func(tx *sql.Tx) (bool, error) {
		var admission json.RawMessage
		if prepare != nil {
			var err error
			admission, err = prepare(tx)
			if err != nil {
				return false, err
			}
		}
		updated, err := tx.ExecContext(ctx, `UPDATE match_ticket_members m SET confirmed_at = clock_timestamp(), confirmed_admission = $4::jsonb
			FROM match_tickets t WHERE t.id = m.ticket_id
			AND m.account_id = $1 AND m.ticket_id = $2 AND m.confirmed_at IS NULL AND t.batch_id = $3
			AND t.match_state = 'confirming' AND t.confirm_until > clock_timestamp()`, account, ticket.ID, ticket.Batch, admission)
		if err := expectMatchChanges(updated, err, 1); err != nil {
			if errors.Is(err, ErrConflict) {
				return false, ErrConfirmationExpired
			}
			return false, err
		}
		if err := publishConfirmation(ctx, tx, ticket.Batch); err != nil {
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

// ConfirmedAdmissionTx reads a member's prepared actor data for this allocation.
func ConfirmedAdmissionTx(ctx context.Context, tx *sql.Tx, batch, mode, account string) (json.RawMessage, error) {
	var admission json.RawMessage
	err := tx.QueryRowContext(ctx, `SELECT m.confirmed_admission FROM match_ticket_members m
		JOIN match_tickets t ON t.id=m.ticket_id WHERE t.batch_id=$1 AND t.mode_key=$2 AND m.account_id=$3
		AND t.match_state='allocating' AND t.expires_at>statement_timestamp() AND m.confirmed_admission IS NOT NULL`,
		batch, mode, account).Scan(&admission)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrConflict
	}
	return admission, err
}

// PreparationTx reports an open proposal or an allocation carrying the frozen admission.
func PreparationTx(ctx context.Context, tx *sql.Tx, account string, modes []string, exceptBatch string) (preparing, ready bool, err error) {
	if len(modes) == 0 {
		return false, false, nil
	}
	err = tx.QueryRowContext(ctx, `SELECT TRUE,m.confirmed_at IS NOT NULL OR t.match_state<>'confirming'
		FROM match_ticket_members m JOIN match_tickets t ON t.id=m.ticket_id
		WHERE m.account_id=$1 AND t.mode_key=ANY($2::varchar[]) AND t.expires_at>statement_timestamp()
		AND ($3='' OR t.batch_id<>$3) AND (t.match_state IN ('preparing','allocating') OR
			(t.match_state='confirming' AND t.confirm_until>statement_timestamp()))`, account, modes, exceptBatch).Scan(&preparing, &ready)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return
}

func (r Repository) WithdrawConfirmation(ctx context.Context, account string, ticket *Ticket) error {
	_, err := inTx(ctx, r, func(tx *sql.Tx) (struct{}, error) {
		updated, err := tx.ExecContext(ctx, `UPDATE match_ticket_members m SET confirmed_at=NULL, confirmed_admission=NULL
			FROM match_tickets t WHERE t.id=m.ticket_id AND m.account_id=$1 AND t.id=$2
			AND t.batch_id=$3 AND t.match_state='confirming' AND t.confirm_until>clock_timestamp()`, account, ticket.ID, ticket.Batch)
		if err := expectMatchChanges(updated, err, 1); err != nil {
			if errors.Is(err, ErrConflict) {
				return struct{}{}, ErrConfirmationExpired
			}
			return struct{}{}, err
		}
		return struct{}{}, publishConfirmation(ctx, tx, ticket.Batch)
	})
	return err
}

func (r Repository) ExpireConfirmations(ctx context.Context) error {
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT confirm_until, batch_id FROM match_tickets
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
		if err := r.ResolveConfirmation(ctx, batch, "", "", false); err != nil {
			return err
		}
	}
	return nil
}

func (r Repository) ResolveConfirmation(ctx context.Context, batch, decliningTicket, account string, remove bool) error {
	_, err := inTx(ctx, r, func(tx *sql.Tx) (struct{}, error) {
		if err := publishConfirmation(ctx, tx, batch); err != nil {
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
				ConfirmationTimeout, batch); err != nil {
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
				ConfirmationDeclined, account, decliningTicket, batch)
			if err := expectMatchChanges(updated, err, 1); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, requeueBatchTx(ctx, tx, batch, "confirming", "", []string{"confirmation_next_state"})
	})
	return err
}

// requeueBatchTx resets votes before detaching peer tickets from a proposal.
// A withdrawing ticket is excluded from the requeue and removed by its caller.
func requeueBatchTx(ctx context.Context, tx *sql.Tx, batch, state, withdrawing string, clearFields []string) error {
	_, err := tx.ExecContext(ctx, `UPDATE match_ticket_members m SET confirmed_at = NULL, confirmed_admission = NULL
        FROM match_tickets t WHERE t.id = m.ticket_id AND t.batch_id = $1
        AND t.match_state = $2 AND m.confirmed_at IS NOT NULL`, batch, state)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'queued', batch_id = NULL,
        payload = payload - COALESCE($4::text[], ARRAY[]::text[]),
        confirm_until = NULL, retry_at = statement_timestamp()
        WHERE batch_id = $1 AND match_state = $2 AND ($3 = '' OR id <> $3)`, batch, state, withdrawing, clearFields)
	return err
}

func publishConfirmation(ctx context.Context, tx *sql.Tx, batch string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO live_topics (topic)
		SELECT CONCAT($2::text, m.account_id) FROM match_tickets t JOIN match_ticket_members m ON m.ticket_id = t.id
		WHERE t.batch_id = $1 AND t.match_state = 'confirming' ORDER BY m.account_id
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, batch, topicPrefix)
	return err
}
