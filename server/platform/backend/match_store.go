package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
)

// PostgreSQL scopes advisory locks to the database. This key is separate
// from the schema lock and shared by every matchmaking process.
const matchGateKey int64 = 0x41737472614d6174

func (m *Matchmaker) coordinate(ctx context.Context, waitSeconds int, work func() error) (outcome error) {
	acquire := ctx
	if waitSeconds > 0 {
		var cancel context.CancelFunc
		acquire, cancel = context.WithTimeout(ctx, time.Duration(waitSeconds)*time.Second)
		defer cancel()
	}
	conn, err := m.acquireGate(acquire, waitSeconds > 0)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return netcode.ErrRoomBusy
		}
		return err
	}
	if conn == nil {
		return nil
	}
	defer conn.Close()
	defer func() {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		var freed bool
		if err := conn.QueryRowContext(release, `SELECT pg_advisory_unlock($1)`, matchGateKey).Scan(&freed); err != nil || !freed {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			outcome = errors.Join(outcome, err, errors.New("release matchmaking lock"))
		}
	}()
	return work()
}

func (m *Matchmaker) acquireGate(ctx context.Context, wait bool) (*sql.Conn, error) {
	for {
		conn, err := m.store.db.Conn(ctx)
		if err != nil {
			return nil, err
		}
		var locked bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, matchGateKey).Scan(&locked); err != nil {
			// A lost reply can hide a successful acquisition.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			_ = conn.Close()
			return nil, err
		}
		if locked {
			return conn, nil
		}
		// Leave pooled connections available to the current lock holder.
		_ = conn.Close()
		if !wait {
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

const matchColumns = `t.id, t.match_state, COALESCE(t.batch_id, ''), t.created_at, t.expires_at, t.confirm_until, t.payload`

func fetchTicket(row rowScanner, slot *int) (*matchTicket, error) {
	var ticket matchTicket
	var payload, confirmation []byte
	fields := []any{&ticket.ID, &ticket.State, &ticket.Batch, &ticket.Created, &ticket.Expires, &ticket.ConfirmUntil, &payload}
	if slot != nil {
		fields = append(fields, slot, &ticket.Confirmation.Confirmed, &ticket.confirmationOpen, &confirmation)
	}
	err := row.Scan(fields...)
	if IsMissing(err) {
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

func (m *Matchmaker) ticketFor(ctx context.Context, account string) (*matchTicket, int, error) {
	var slot int
	t, err := fetchTicket(m.store.db.QueryRowContext(ctx, `SELECT `+matchColumns+`, m.slot, m.confirmed_at IS NOT NULL,
		COALESCE(t.confirm_until > statement_timestamp(), FALSE),
		CASE WHEN t.match_state = 'confirming' THEN (
			SELECT jsonb_build_object('players', COUNT(*), 'accepted', COUNT(peer.confirmed_at))
			FROM match_tickets group_ticket JOIN match_ticket_members peer ON peer.ticket_id = group_ticket.id
			WHERE group_ticket.batch_id = t.batch_id AND group_ticket.match_state = 'confirming'
		) END FROM match_ticket_members m
		JOIN match_tickets t ON t.id = m.ticket_id WHERE m.account_id = $1 AND t.expires_at > statement_timestamp()`, account), &slot)
	return t, slot, err
}

func (m *Matchmaker) candidates(ctx context.Context, mode, batch string) ([]*matchTicket, error) {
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
	rows, err := m.store.db.QueryContext(ctx, query+` ORDER BY t.created_at, t.id LIMIT 1024`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tickets []*matchTicket
	for rows.Next() {
		ticket, err := fetchTicket(rows, nil)
		if err != nil {
			return nil, err
		}
		tickets = append(tickets, ticket)
	}
	return tickets, rows.Err()
}

func (m *Matchmaker) prune(ctx context.Context) error {
	if err := m.expireConfirmations(ctx); err != nil {
		return err
	}
	// Retire an in-flight batch as a unit if one of its tickets expires.
	_, err := m.store.db.ExecContext(ctx, `UPDATE match_tickets t SET match_state = 'failed'
		FROM (
			SELECT DISTINCT batch_id FROM match_tickets
			WHERE match_state IN ('preparing', 'allocating') AND expires_at <= statement_timestamp()
		) expired WHERE expired.batch_id = t.batch_id AND t.match_state IN ('preparing', 'allocating')`)
	if err != nil {
		return err
	}
	// Confirming tickets remain present until their deadline settlement can
	// keep a complete view of each party's votes.
	_, err = m.store.db.ExecContext(ctx, `DELETE FROM match_tickets WHERE expires_at <= statement_timestamp() AND match_state <> 'confirming'`)
	return err
}

func (m *Matchmaker) insert(ctx context.Context, ticket *matchTicket) error {
	payload, err := json.Marshal(ticket.Data)
	if err != nil {
		return err
	}
	_, err = InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
		_, err := tx.ExecContext(ctx, `INSERT INTO match_tickets(id, mode_key, party_id, batch_id, match_state, payload, created_at, expires_at)
			VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, $6::jsonb, $7, $8)`, ticket.ID, ticket.Data.Request.Mode, ticket.Data.Request.PartyID,
			ticket.Batch, ticket.State, string(payload), ticket.Created, ticket.Expires)
		if err != nil {
			return struct{}{}, DuplicateRecord(err)
		}
		for slot, member := range ticket.Data.Members {
			if _, err := tx.ExecContext(ctx, `INSERT INTO match_ticket_members(account_id, ticket_id, slot) VALUES ($1, $2, $3)`,
				member.Account, ticket.ID, slot); err != nil {
				return struct{}{}, DuplicateRecord(err)
			}
		}
		return struct{}{}, notifyMatch(ctx, tx, ticket)
	})
	return err
}

func (m *Matchmaker) beginBatch(ctx context.Context, tickets []*matchTicket, state string, timeout time.Duration) error {
	batch := tickets[0].ID
	var confirmationNext string
	if timeout != 0 {
		confirmationNext, state = state, "confirming"
	}
	if state != "allocating" {
		// A cancellation can requeue the oldest ticket into a different batch.
		batch = rand.Text()
	}
	_, err := InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
		var deadline *time.Time
		if timeout != 0 {
			var now time.Time
			if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
				return struct{}{}, err
			}
			until := now.Add(timeout)
			for _, ticket := range tickets {
				if ticket.Expires.Before(until) {
					until = ticket.Expires
				}
			}
			deadline = &until
		}
		for _, ticket := range tickets {
			updated, err := tx.ExecContext(ctx, `UPDATE match_tickets SET batch_id = $1, match_state = $2, confirm_until = $3,
				retry_at = clock_timestamp(),
				payload = CASE WHEN $5::text = '' THEN payload
					ELSE payload || jsonb_build_object('confirmation_next_state', $5::text) END
				WHERE id = $4 AND match_state = 'queued' AND expires_at > clock_timestamp()`,
				batch, state, deadline, ticket.ID, confirmationNext)
			if err := expectMatchChanges(updated, err, 1); err != nil {
				return struct{}{}, err
			}
		}
		if state == "confirming" {
			return struct{}{}, publishMatchConfirmation(ctx, tx, batch)
		}
		return struct{}{}, nil
	})
	if err == nil {
		for _, ticket := range tickets {
			ticket.Batch, ticket.State = batch, state
			ticket.Data.ConfirmationNext = confirmationNext
		}
	}
	return err
}

func (m *Matchmaker) commitMatchPlan(ctx context.Context, tickets []*matchTicket, plan MatchRoomPlan) error {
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
	_, err = InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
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

func (m *Matchmaker) failMatchBatch(ctx context.Context, tickets []*matchTicket) error {
	_, err := InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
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

func (m *Matchmaker) delayMatchBatch(ctx context.Context, batch string) error {
	_, err := m.store.db.ExecContext(ctx, `UPDATE match_tickets SET retry_at = statement_timestamp() + INTERVAL '2 seconds'
		WHERE batch_id = $1 AND match_state IN ('preparing', 'allocating')`, batch)
	return err
}

func requeueUnallocatedPeers(ctx context.Context, tx *sql.Tx, cancel *matchTicket) error {
	if err := resetConfirmationVotes(ctx, tx, cancel.Batch, "preparing"); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'queued', batch_id = NULL,
		retry_at = statement_timestamp(), confirm_until = NULL
		WHERE batch_id = $1 AND match_state = 'preparing' AND id <> $2`, cancel.Batch, cancel.ID)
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

func (m *Matchmaker) complete(ctx context.Context, tickets []*matchTicket, grants []JoinGrant) error {
	_, err := InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
		for _, ticket := range tickets {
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
				return struct{}{}, err
			}
			updated, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'matched', payload = $1::jsonb, expires_at = $2
				WHERE id = $3 AND batch_id = $4 AND match_state = 'allocating'`, string(body), ticket.Expires, ticket.ID, ticket.Batch)
			if err := expectMatchChanges(updated, err, 1); err != nil {
				return struct{}{}, err
			}
			if err := notifyMatch(ctx, tx, ticket); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

func (m *Matchmaker) count(ctx context.Context) (int, error) {
	var count int
	err := m.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_tickets
		WHERE expires_at > statement_timestamp() AND match_state IN ('queued', 'confirming', 'preparing', 'allocating')`).Scan(&count)
	return count, err
}

func notifyMatch(ctx context.Context, tx *sql.Tx, ticket *matchTicket) error {
	for _, member := range ticket.Data.Members {
		if err := markLive(ctx, tx, matchTopic(member.Account)); err != nil {
			return err
		}
	}
	return nil
}
