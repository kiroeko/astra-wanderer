package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"hash/fnv"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

// The shared gate protects admission, roster changes, and short state transitions.
const matchGateKey int64 = 0x41737472614d6174

func (m *Matchmaker) coordinate(ctx context.Context, waitSeconds int, work func() error) error {
	return m.withMatchGate(ctx, matchGateKey, waitSeconds, work)
}

func matchModeGate(mode string) int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(mode))
	return int64(0x4d00000000000000 | hash.Sum64()&0x00ffffffffffffff)
}

func (m *Matchmaker) withMatchGate(ctx context.Context, key int64, waitSeconds int, work func() error) (outcome error) {
	acquire := ctx
	if waitSeconds > 0 {
		var cancel context.CancelFunc
		acquire, cancel = context.WithTimeout(ctx, time.Duration(waitSeconds)*time.Second)
		defer cancel()
	}
	conn, err := m.acquireGate(acquire, key, waitSeconds > 0)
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
		if err := conn.QueryRowContext(release, `SELECT pg_advisory_unlock($1)`, key).Scan(&freed); err != nil || !freed {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			outcome = errors.Join(outcome, err, errors.New("release matchmaking lock"))
		}
	}()
	return work()
}

func (m *Matchmaker) acquireGate(ctx context.Context, key int64, wait bool) (*sql.Conn, error) {
	for {
		conn, err := m.store.db.Conn(ctx)
		if err != nil {
			return nil, err
		}
		var locked bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&locked); err != nil {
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
	limit := maxMatchQueueLimit
	if batch != "" {
		limit = 64
	}
	args = append(args, limit)
	rows, err := m.store.db.QueryContext(ctx, query+` ORDER BY t.created_at, t.id LIMIT $`+strconv.Itoa(len(args)), args...)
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

// Take one eligibility snapshot for the mode sweep. A batch that fails or
// becomes due while the sweep runs is eligible again on the next sweep.
func (m *Matchmaker) dueMatchBatches(ctx context.Context, mode string, limit int) ([]string, error) {
	rows, err := m.store.db.QueryContext(ctx, `SELECT batch_id FROM (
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

func (m *Matchmaker) prune(ctx context.Context) error {
	if err := m.expireConfirmations(ctx); err != nil {
		return err
	}
	_, err := m.store.db.ExecContext(ctx, `DELETE FROM match_tickets WHERE expires_at <= statement_timestamp()
		AND match_state IN ('queued', 'matched', 'failed')`)
	return err
}

// Placement and retirement of incomplete batches use the same mode gate.
func (m *Matchmaker) pruneMatchPlacements(ctx context.Context, mode string) error {
	updated, err := m.store.db.ExecContext(ctx, `UPDATE match_tickets t SET match_state = 'failed'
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
	_, err = m.store.db.ExecContext(ctx, `DELETE FROM match_tickets WHERE mode_key = $1
		AND match_state = 'failed' AND expires_at <= statement_timestamp()`, mode)
	return err
}

func (m *Matchmaker) expiredPlacementModes(ctx context.Context) ([]string, error) {
	rows, err := m.store.db.QueryContext(ctx, `SELECT DISTINCT mode_key FROM match_tickets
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
		if err := notifyMatch(ctx, tx, ticket); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, admission.RequireOpen(ctx, tx, ticket.Data.Request.Mode)
	})
	return err
}

func (m *Matchmaker) beginMatchGroups(ctx context.Context, groups [][]*matchTicket, policy MatchPolicy, resume *matchQueuePosition) error {
	state := matchAssignmentState(policy)
	timeout := policy.ConfirmationTimeout
	var confirmationNext string
	if timeout != 0 {
		confirmationNext, state = state, "confirming"
	}
	batches := make([]string, len(groups))
	_, err := InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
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

func beginMatchGroup(ctx context.Context, tx *sql.Tx, group []*matchTicket, batch, state, confirmationNext string,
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
		return publishMatchConfirmation(ctx, tx, batch)
	}
	return nil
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
	waits := make([]float64, 0, len(tickets))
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
			var wait float64
			err = tx.QueryRowContext(ctx, `UPDATE match_tickets SET match_state = 'matched', payload = $1::jsonb, expires_at = $2
				WHERE id = $3 AND batch_id = $4 AND match_state = 'allocating'
				RETURNING EXTRACT(EPOCH FROM clock_timestamp() - created_at)::double precision`, string(body), ticket.Expires, ticket.ID, ticket.Batch).Scan(&wait)
			if IsMissing(err) {
				return struct{}{}, ErrConflict
			}
			if err != nil {
				return struct{}{}, err
			}
			if ticket.Data.Request.RoomID == "" {
				waits = append(waits, wait)
			}
			if err := notifyMatch(ctx, tx, ticket); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	if err == nil && len(waits) != 0 {
		m.queueStats.observeWait(tickets[0].Data.Request.Mode, waits)
	}
	return err
}

func (m *Matchmaker) count(ctx context.Context) (int, error) {
	var count int
	err := m.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_tickets
		WHERE expires_at > statement_timestamp() AND match_state IN ('queued', 'confirming', 'preparing', 'allocating')`).Scan(&count)
	return count, err
}

func (m *Matchmaker) countMode(ctx context.Context, mode string) (int, error) {
	var count int
	err := m.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_tickets WHERE mode_key = $1
		AND expires_at > statement_timestamp() AND match_state IN ('queued', 'confirming', 'preparing', 'allocating')`, mode).Scan(&count)
	return count, err
}

func (m *Matchmaker) queuePosition(ctx context.Context, mode string) (*matchQueuePosition, error) {
	var position matchQueuePosition
	err := m.store.db.QueryRowContext(ctx, `SELECT next_created_at, next_ticket_id FROM match_queue_positions WHERE mode_key = $1`, mode).
		Scan(&position.created, &position.id)
	if IsMissing(err) {
		return nil, nil
	}
	return &position, err
}

func (m *Matchmaker) saveQueuePosition(ctx context.Context, mode string, position *matchQueuePosition) error {
	return writeMatchQueuePosition(ctx, m.store.db, mode, position)
}

func writeMatchQueuePosition(ctx context.Context, db liveWriter, mode string, position *matchQueuePosition) error {
	if position == nil {
		_, err := db.ExecContext(ctx, `DELETE FROM match_queue_positions WHERE mode_key = $1`, mode)
		return err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO match_queue_positions(mode_key, next_created_at, next_ticket_id)
		VALUES ($1, $2, $3) ON CONFLICT (mode_key) DO UPDATE
		SET next_created_at = EXCLUDED.next_created_at, next_ticket_id = EXCLUDED.next_ticket_id`, mode, position.created, position.id)
	return err
}

func notifyMatch(ctx context.Context, tx *sql.Tx, ticket *matchTicket) error {
	for _, member := range ticket.Data.Members {
		if err := markLive(ctx, tx, matchTopic(member.Account)); err != nil {
			return err
		}
	}
	return nil
}
