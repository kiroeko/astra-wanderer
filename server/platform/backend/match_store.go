package backend

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
)

const matchGateName = `CONCAT('astra-match-', LEFT(SHA2(DATABASE(), 256), 40))`

func (m *Matchmaker) coordinate(ctx context.Context, waitSeconds int, work func() error) (outcome error) {
	conn, err := m.store.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var acquired sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT GET_LOCK(`+matchGateName+`, ?)`, waitSeconds).Scan(&acquired); err != nil {
		conn.Raw(func(any) error { return driver.ErrBadConn })
		return err
	}
	if !acquired.Valid || acquired.Int64 != 1 {
		if waitSeconds == 0 {
			return nil
		}
		return netcode.ErrRoomBusy
	}
	defer func() {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		var freed sql.NullInt64
		if err := conn.QueryRowContext(release, `SELECT RELEASE_LOCK(`+matchGateName+`)`).Scan(&freed); err != nil || !freed.Valid || freed.Int64 != 1 {
			conn.Raw(func(any) error { return driver.ErrBadConn })
			outcome = errors.Join(outcome, err, errors.New("release matchmaking lock"))
		}
	}()
	return work()
}

const matchColumns = `t.id, t.match_state, COALESCE(t.batch_id, ''), t.created_at, t.expires_at, t.payload`

func fetchTicket(row rowScanner, slot *int) (*matchTicket, error) {
	var ticket matchTicket
	var payload []byte
	fields := []any{&ticket.ID, &ticket.State, &ticket.Batch, &ticket.Created, &ticket.Expires, &payload}
	if slot != nil {
		fields = append(fields, slot)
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
	return &ticket, nil
}

func (m *Matchmaker) ticketFor(ctx context.Context, account string) (*matchTicket, int, error) {
	var slot int
	t, err := fetchTicket(m.store.db.QueryRowContext(ctx, `SELECT `+matchColumns+`, m.slot FROM match_ticket_members m
		JOIN match_tickets t ON t.id = m.ticket_id WHERE m.account_id = ? AND t.expires_at > UTC_TIMESTAMP(6)`, account), &slot)
	return t, slot, err
}

func (m *Matchmaker) candidates(ctx context.Context, mode, batch string) ([]*matchTicket, error) {
	query := `SELECT ` + matchColumns + ` FROM match_tickets t WHERE t.expires_at > UTC_TIMESTAMP(6) AND `
	value := mode
	if batch == "" {
		query += `t.match_state = 'queued' AND t.mode_key = ?`
	} else {
		query += `t.match_state = 'allocating' AND t.batch_id = ?`
		value = batch
	}
	rows, err := m.store.db.QueryContext(ctx, query+` ORDER BY t.created_at, t.id LIMIT 1024`, value)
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
	// Retire an allocating batch as a unit if one of its tickets expires.
	_, err := m.store.db.ExecContext(ctx, `UPDATE match_tickets t JOIN (
		SELECT batch_id FROM (SELECT DISTINCT batch_id FROM match_tickets
			WHERE match_state = 'allocating' AND expires_at <= UTC_TIMESTAMP(6)) expired
		) e ON e.batch_id = t.batch_id SET t.match_state = 'failed' WHERE t.match_state = 'allocating'`)
	if err != nil {
		return err
	}
	_, err = m.store.db.ExecContext(ctx, `DELETE FROM match_tickets WHERE expires_at <= UTC_TIMESTAMP(6)`)
	return err
}

func (m *Matchmaker) insert(ctx context.Context, ticket *matchTicket) error {
	payload, err := json.Marshal(ticket.Data)
	if err != nil {
		return err
	}
	_, err = InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
		_, err := tx.ExecContext(ctx, `INSERT INTO match_tickets(id, mode_key, party_id, batch_id, match_state, payload, created_at, expires_at)
			VALUES (?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?, ?)`, ticket.ID, ticket.Data.Request.Mode, ticket.Data.Request.PartyID,
			ticket.Batch, ticket.State, string(payload), ticket.Created, ticket.Expires)
		if err != nil {
			return struct{}{}, DuplicateRecord(err)
		}
		for slot, member := range ticket.Data.Members {
			if _, err := tx.ExecContext(ctx, `INSERT INTO match_ticket_members(account_id, ticket_id, slot) VALUES (?, ?, ?)`,
				member.Account, ticket.ID, slot); err != nil {
				return struct{}{}, DuplicateRecord(err)
			}
		}
		return struct{}{}, notifyMatch(ctx, tx, ticket)
	})
	return err
}

func (m *Matchmaker) beginBatch(ctx context.Context, tickets []*matchTicket) error {
	batch := tickets[0].ID
	_, err := InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
		for _, ticket := range tickets {
			if _, err := tx.ExecContext(ctx, `UPDATE match_tickets SET batch_id = ?, match_state = 'allocating',
				retry_at = UTC_TIMESTAMP(6) WHERE id = ?`, batch, ticket.ID); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	if err == nil {
		for _, ticket := range tickets {
			ticket.Batch, ticket.State = batch, "allocating"
		}
	}
	return err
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
			if _, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'matched', payload = ?, expires_at = ?
				WHERE id = ?`, string(body), ticket.Expires, ticket.ID); err != nil {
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
		WHERE expires_at > UTC_TIMESTAMP(6) AND match_state IN ('queued', 'allocating')`).Scan(&count)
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
