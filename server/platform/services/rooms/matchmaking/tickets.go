package matchmaking

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

const MaxQueueLimit = 4096

const matchColumns = `t.id, t.match_state, COALESCE(t.batch_id, ''), t.created_at, t.expires_at, t.confirm_until, t.payload`

func fetchTicket(row rowScanner, slot *int) (*Ticket, error) {
	var ticket Ticket
	var payload, confirmation []byte
	fields := []any{&ticket.ID, &ticket.State, &ticket.Batch, &ticket.Created, &ticket.Expires, &ticket.ConfirmUntil, &payload}
	if slot != nil {
		fields = append(fields, slot, &ticket.Confirmation.Confirmed, &ticket.ConfirmationOpen, &confirmation)
	}
	err := row.Scan(fields...)
	if isMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(payload, &ticket.Data); err != nil {
		return nil, err
	}
	if ticket.Data.FormatVersion != 1 || len(ticket.Data.Members) == 0 {
		return nil, errors.New("invalid stored matchmaking ticket")
	}
	if ticket.State == "confirming" {
		if ticket.Batch == "" || !ticket.ConfirmUntil.Valid || slot == nil ||
			ticket.Data.ConfirmationNext != "preparing" && ticket.Data.ConfirmationNext != "allocating" {
			return nil, errors.New("invalid stored match confirmation")
		}
		if err := json.Unmarshal(confirmation, &ticket.Confirmation); err != nil {
			return nil, err
		}
	}
	return &ticket, nil
}

func (r Repository) TicketFor(ctx context.Context, account string) (*Ticket, int, error) {
	var slot int
	t, err := fetchTicket(r.db.QueryRowContext(ctx, `SELECT `+matchColumns+`, m.slot, m.confirmed_at IS NOT NULL,
		COALESCE(t.confirm_until > statement_timestamp(), FALSE),
		CASE WHEN t.match_state = 'confirming' THEN (
			SELECT jsonb_build_object('players', COUNT(*), 'accepted', COUNT(peer.confirmed_at))
			FROM match_tickets group_ticket JOIN match_ticket_members peer ON peer.ticket_id = group_ticket.id
			WHERE group_ticket.batch_id = t.batch_id AND group_ticket.match_state = 'confirming'
		) END FROM match_ticket_members m
		JOIN match_tickets t ON t.id = m.ticket_id WHERE m.account_id = $1 AND t.expires_at > statement_timestamp()`, account), &slot)
	return t, slot, err
}

func (r Repository) Candidates(ctx context.Context, mode, batch string) ([]*Ticket, error) {
	query := `SELECT ` + matchColumns + ` FROM match_tickets t WHERE t.mode_key = $1 AND `
	args := []any{mode}
	if batch == "" {
		query += `t.match_state = 'queued' AND t.expires_at > statement_timestamp()`
	} else {
		// The allocator must see every ticket in an in-flight batch even
		// when a ticket expires between the vote and the room allocation.
		query += `t.match_state IN ('preparing', 'allocating') AND t.batch_id = $2`
		args = append(args, batch)
	}
	limit := MaxQueueLimit
	if batch != "" {
		limit = 64
	}
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, query+` ORDER BY t.created_at, t.id LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tickets []*Ticket
	for rows.Next() {
		ticket, err := fetchTicket(rows, nil)
		if err != nil {
			return nil, err
		}
		tickets = append(tickets, ticket)
	}
	return tickets, rows.Err()
}

// Take one eligibility snapshot for the mode sweep. A batch that fails or
// becomes due while the sweep runs is eligible again on the next sweep.
func (r Repository) DueBatches(ctx context.Context, mode string, limit int) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT batch_id FROM (
		SELECT DISTINCT ON (batch_id) batch_id, retry_at, created_at, id
		FROM match_tickets
		WHERE mode_key = $1 AND match_state IN ('preparing', 'allocating') AND retry_at <= statement_timestamp()
		ORDER BY batch_id, retry_at, created_at, id
	) due ORDER BY retry_at, created_at, id LIMIT $2`, mode, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batches []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		batches = append(batches, id)
	}
	return batches, rows.Err()
}

func (r Repository) Prune(ctx context.Context) error {
	if err := r.ExpireConfirmations(ctx); err != nil {
		return err
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM match_tickets WHERE expires_at <= statement_timestamp()
		AND match_state IN ('queued', 'matched', 'failed')`)
	return err
}

// Placement and retirement of incomplete batches use the same mode gate.
func (r Repository) PrunePlacements(ctx context.Context, mode string) error {
	updated, err := r.db.ExecContext(ctx, `UPDATE match_tickets t SET match_state = 'failed'
		FROM (
			SELECT DISTINCT batch_id FROM match_tickets
			WHERE mode_key = $1 AND match_state IN ('preparing', 'allocating') AND expires_at <= statement_timestamp()
		) expired WHERE expired.batch_id = t.batch_id AND t.mode_key = $1 AND t.match_state IN ('preparing', 'allocating')`, mode)
	if err != nil {
		return err
	}
	changed, err := updated.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	_, err = r.db.ExecContext(ctx, `DELETE FROM match_tickets WHERE mode_key = $1
		AND match_state = 'failed' AND expires_at <= statement_timestamp()`, mode)
	return err
}

func (r Repository) ExpiredPlacementModes(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT mode_key FROM match_tickets
		WHERE match_state IN ('preparing', 'allocating') AND expires_at <= statement_timestamp()
		ORDER BY mode_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var modes []string
	for rows.Next() {
		var mode string
		if err := rows.Scan(&mode); err != nil {
			return nil, err
		}
		modes = append(modes, mode)
	}
	return modes, rows.Err()
}

func (r Repository) Insert(ctx context.Context, ticket *Ticket) error {
	payload, err := json.Marshal(ticket.Data)
	if err != nil {
		return err
	}
	_, err = inTx(ctx, r, func(tx *sql.Tx) (struct{}, error) {
		_, err := tx.ExecContext(ctx, `INSERT INTO match_tickets(id, mode_key, party_id, batch_id, match_state, payload, created_at, expires_at)
			VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, $6::jsonb, $7, $8)`, ticket.ID, ticket.Data.Request.Mode, ticket.Data.Request.PartyID,
			ticket.Batch, ticket.State, string(payload), ticket.Created, ticket.Expires)
		if err != nil {
			return struct{}{}, duplicateTicket(err)
		}
		for slot, member := range ticket.Data.Members {
			if _, err := tx.ExecContext(ctx, `INSERT INTO match_ticket_members(account_id, ticket_id, slot) VALUES ($1, $2, $3)`,
				member.Account, ticket.ID, slot); err != nil {
				return struct{}{}, duplicateTicket(err)
			}
		}
		if err := notifyMatch(ctx, tx, ticket); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, admission.RequireOpen(ctx, tx, ticket.Data.Request.Mode)
	})
	return err
}

// BeginGroups moves every selected group and its continuation in one commit.
// A group expiring or admission being paused aborts the entire selection.
func (r Repository) BeginGroups(ctx context.Context, groups [][]*Ticket, state string, timeout time.Duration, resume *QueuePosition,
	authorize func(context.Context, *sql.Tx) error) error {
	var confirmationNext string
	if timeout != 0 {
		confirmationNext, state = state, "confirming"
	}
	batches := make([]string, len(groups))
	_, err := inTx(ctx, r, func(tx *sql.Tx) (struct{}, error) {
		if authorize != nil {
			if err := authorize(ctx, tx); err != nil {
				return struct{}{}, err
			}
		}
		var now time.Time
		if timeout != 0 {
			if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
				return struct{}{}, err
			}
		}
		for index, group := range groups {
			batch := group[0].ID
			if state != "allocating" {
				// A cancellation can requeue the oldest ticket into a different batch.
				batch = rand.Text()
			}
			batches[index] = batch
			if err := beginMatchGroup(ctx, tx, group, batch, state, confirmationNext, now, timeout); err != nil {
				return struct{}{}, err
			}
		}
		mode := groups[0][0].Data.Request.Mode
		if resume != nil {
			if err := writeMatchQueuePosition(ctx, tx, mode, resume); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, admission.RequireOpen(ctx, tx, mode)
	})
	if err == nil {
		for index, group := range groups {
			for _, ticket := range group {
				ticket.Batch, ticket.State = batches[index], state
				ticket.Data.ConfirmationNext = confirmationNext
			}
		}
	}
	return err
}

func beginMatchGroup(ctx context.Context, tx *sql.Tx, group []*Ticket, batch, state, confirmationNext string,
	now time.Time, timeout time.Duration) error {
	ids := make([]string, len(group))
	until := now.Add(timeout)
	for i, ticket := range group {
		ids[i] = ticket.ID
		if ticket.Expires.Before(until) {
			until = ticket.Expires
		}
	}
	var deadline *time.Time
	if timeout != 0 {
		deadline = &until
	}
	updated, err := tx.ExecContext(ctx, `UPDATE match_tickets SET batch_id = $1, match_state = $2, confirm_until = $3,
		retry_at = clock_timestamp(),
		payload = CASE WHEN $5::text = '' THEN payload
			ELSE payload || jsonb_build_object('confirmation_next_state', $5::text) END
		WHERE id = ANY($4::text[]) AND match_state = 'queued' AND expires_at > clock_timestamp()`,
		batch, state, deadline, ids, confirmationNext)
	if err := expectMatchChanges(updated, err, len(group)); err != nil {
		return err
	}
	if state == "confirming" {
		return publishConfirmation(ctx, tx, batch)
	}
	return nil
}

func (r Repository) CommitPlan(ctx context.Context, tickets []*Ticket, plan RoomPlan) error {
	anchor := tickets[0]
	if anchor.Batch == "" {
		return ErrConflict
	}
	data := anchor.Data
	data.RoomPlan = &plan
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = inTx(ctx, r, func(tx *sql.Tx) (struct{}, error) {
		updated, err := tx.ExecContext(ctx, `UPDATE match_tickets SET payload = $1::jsonb
			WHERE id = $2 AND batch_id = $3 AND match_state = 'preparing'`, string(payload), anchor.ID, anchor.Batch)
		if err := expectMatchChanges(updated, err, 1); err != nil {
			return struct{}{}, err
		}
		updated, err = tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'allocating',
			retry_at = clock_timestamp() WHERE batch_id = $1 AND match_state = 'preparing' AND expires_at > clock_timestamp()`, anchor.Batch)
		return struct{}{}, expectMatchChanges(updated, err, len(tickets))
	})
	if err == nil {
		anchor.Data = data
		for _, ticket := range tickets {
			ticket.State = "allocating"
		}
	}
	return err
}

func (r Repository) FailBatch(ctx context.Context, tickets []*Ticket) error {
	_, err := inTx(ctx, r, func(tx *sql.Tx) (struct{}, error) {
		updated, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'failed'
			WHERE batch_id = $1 AND match_state IN ('preparing', 'allocating')`, tickets[0].Batch)
		if err := expectMatchChanges(updated, err, len(tickets)); err != nil {
			return struct{}{}, err
		}
		for _, ticket := range tickets {
			if err := notifyMatch(ctx, tx, ticket); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

func (r Repository) FailQueued(ctx context.Context, ticket *Ticket) error {
	_, err := inTx(ctx, r, func(tx *sql.Tx) (struct{}, error) {
		updated, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state='failed'
			WHERE id=$1 AND match_state='queued' AND expires_at>statement_timestamp()`, ticket.ID)
		if err := expectMatchChanges(updated, err, 1); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, notifyMatch(ctx, tx, ticket)
	})
	return err
}

// CancelPendingMode retires a closed mode's queue and proposals. Committed
// grants retain the entry window assigned by their room host.
func (r Repository) CancelPendingMode(ctx context.Context, mode string) error {
	_, err := r.db.ExecContext(ctx, `WITH cancelled AS (
		UPDATE match_tickets SET match_state='failed'
		WHERE mode_key=$1 AND match_state IN ('queued','confirming','preparing','allocating')
		RETURNING id
	) INSERT INTO live_topics (topic)
	SELECT DISTINCT $2::text || m.account_id FROM match_ticket_members m JOIN cancelled c ON c.id=m.ticket_id
	ORDER BY 1 ON CONFLICT (topic) DO UPDATE SET revision=live_topics.revision+1`, mode, topicPrefix)
	return err
}

func (r Repository) DelayBatch(ctx context.Context, batch string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE match_tickets SET retry_at = statement_timestamp() + INTERVAL '2 seconds'
		WHERE batch_id = $1 AND match_state IN ('preparing', 'allocating')`, batch)
	return err
}

func expectMatchChanges(result sql.Result, err error, want int) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != int64(want) {
		return ErrConflict
	}
	return nil
}

// Complete commits all room grants and their live revisions together. The
// caller's ticket views change only after the durable write succeeds.
func (r Repository) Complete(ctx context.Context, tickets []*Ticket, grants []admission.Grant) ([]float64, error) {
	required := 0
	for _, ticket := range tickets {
		required += len(ticket.Data.Members)
	}
	if len(tickets) == 0 || len(grants) != required {
		return nil, ErrInvalid
	}
	updated := make([]Ticket, len(tickets))
	waits, err := inTx(ctx, r, func(tx *sql.Tx) ([]float64, error) {
		waits := make([]float64, 0, len(tickets))
		for index, original := range tickets {
			ticket := &updated[index]
			*ticket = *original
			count := len(ticket.Data.Members)
			ticket.Data.Grants, grants = grants[:count], grants[count:]
			ticket.State = "matched"
			for _, grant := range ticket.Data.Grants {
				if grant.ExpiresAt.Before(ticket.Expires) {
					ticket.Expires = grant.ExpiresAt
				}
			}
			body, err := json.Marshal(ticket.Data)
			if err != nil {
				return nil, err
			}
			var wait float64
			err = tx.QueryRowContext(ctx, `UPDATE match_tickets SET match_state = 'matched', payload = $1::jsonb, expires_at = $2
				WHERE id = $3 AND batch_id = $4 AND match_state = 'allocating'
				RETURNING EXTRACT(EPOCH FROM clock_timestamp() - created_at)::double precision`, string(body), ticket.Expires, ticket.ID, ticket.Batch).Scan(&wait)
			if isMissing(err) {
				return nil, ErrConflict
			}
			if err != nil {
				return nil, err
			}
			if ticket.Data.Request.RoomID == "" {
				waits = append(waits, wait)
			}
			if err := notifyMatch(ctx, tx, ticket); err != nil {
				return nil, err
			}
		}
		return waits, nil
	})
	if err != nil {
		return nil, err
	}
	for index, ticket := range tickets {
		*ticket = updated[index]
	}
	return waits, nil
}

func (r Repository) Count(ctx context.Context) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_tickets
		WHERE expires_at > statement_timestamp() AND match_state IN ('queued', 'confirming', 'preparing', 'allocating')`).Scan(&count)
	return count, err
}

func (r Repository) CountMode(ctx context.Context, mode string) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_tickets WHERE mode_key = $1
		AND expires_at > statement_timestamp() AND match_state IN ('queued', 'confirming', 'preparing', 'allocating')`, mode).Scan(&count)
	return count, err
}

func (r Repository) Position(ctx context.Context, mode string) (*QueuePosition, error) {
	var position QueuePosition
	err := r.db.QueryRowContext(ctx, `SELECT next_created_at, next_ticket_id FROM match_queue_positions WHERE mode_key = $1`, mode).
		Scan(&position.Created, &position.ID)
	if isMissing(err) {
		return nil, nil
	}
	return &position, err
}

func (r Repository) SavePosition(ctx context.Context, mode string, position *QueuePosition) error {
	return writeMatchQueuePosition(ctx, r.db, mode, position)
}

func writeMatchQueuePosition(ctx context.Context, db statementWriter, mode string, position *QueuePosition) error {
	if position == nil {
		_, err := db.ExecContext(ctx, `DELETE FROM match_queue_positions WHERE mode_key = $1`, mode)
		return err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO match_queue_positions(mode_key, next_created_at, next_ticket_id)
		VALUES ($1, $2, $3) ON CONFLICT (mode_key) DO UPDATE
		SET next_created_at = EXCLUDED.next_created_at, next_ticket_id = EXCLUDED.next_ticket_id`, mode, position.Created, position.ID)
	return err
}

func notifyMatch(ctx context.Context, tx *sql.Tx, ticket *Ticket) error {
	for _, member := range ticket.Data.Members {
		if err := notifyMatchAccount(ctx, tx, member.Account); err != nil {
			return err
		}
	}
	return nil
}

func notifyMatchAccount(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO live_topics (topic) VALUES ($1) ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1", Topic(account))
	return err
}

func isMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

// Now gives callers the database time used for queue and proposal deadlines.
func (r Repository) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := r.db.QueryRowContext(ctx, "SELECT statement_timestamp()").Scan(&now)
	return now, err
}

func (r Repository) BatchExpired(ctx context.Context, batch string) (bool, error) {
	var expired bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM match_tickets
		WHERE batch_id = $1 AND match_state IN ('preparing', 'allocating') AND expires_at <= statement_timestamp())`, batch).Scan(&expired)
	return expired, err
}

func (r Repository) DropMember(ctx context.Context, account, ticket string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM match_ticket_members WHERE account_id = $1 AND ticket_id = $2`, account, ticket)
	return err
}

func (r Repository) Delete(ctx context.Context, ticket *Ticket) error {
	_, err := inTx(ctx, r, func(tx *sql.Tx) (struct{}, error) {
		if ticket.State == "preparing" {
			if err := requeueBatchTx(ctx, tx, ticket.Batch, "preparing", ticket.ID, nil); err != nil {
				return struct{}{}, err
			}
		}
		deleted, err := tx.ExecContext(ctx, `DELETE FROM match_tickets WHERE id = $1 AND match_state = $2
			AND COALESCE(batch_id, '') = $3`, ticket.ID, ticket.State, ticket.Batch)
		if err := expectMatchChanges(deleted, err, 1); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, notifyMatch(ctx, tx, ticket)
	})
	return err
}

func (r Repository) PartyInFlight(ctx context.Context, party string) (bool, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_tickets WHERE party_id = $1
		AND match_state IN ('confirming', 'preparing', 'allocating')`, party).Scan(&count)
	return count != 0, err
}
