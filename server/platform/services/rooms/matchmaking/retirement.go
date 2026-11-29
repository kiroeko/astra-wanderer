package matchmaking

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type retiringTicket struct {
	id, state, mode, batch string
	active                 bool
	payload                []byte
	ownedRoom              bool
}

// HasPendingAccountActivityTx is for lifecycle changes coordinated by
// LockAccountActivityTx. Issued room admissions are checked by the caller.
func HasPendingAccountActivityTx(ctx context.Context, tx *sql.Tx, account string) (bool, error) {
	var pending bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM match_ticket_members m JOIN match_tickets t ON t.id = m.ticket_id WHERE m.account_id = $1
		AND t.expires_at > statement_timestamp() AND t.match_state IN ('queued', 'confirming', 'preparing', 'allocating'))`, account).Scan(&pending)
	return pending, err
}

// RetireAccountTx removes a departing account's matchmaking references while
// retaining viable placements. The caller holds LockAccountActivityTx and the
// account's lifecycle locks through commit.
func RetireAccountTx(ctx context.Context, tx *sql.Tx, account string) error {
	rows, err := tx.QueryContext(ctx, `SELECT t.id, t.match_state, t.mode_key, COALESCE(t.batch_id, ''),
		t.expires_at > statement_timestamp(), t.payload, COALESCE(t.payload->'grants' @> deleted.grant, FALSE)
		FROM match_tickets t CROSS JOIN (
			SELECT jsonb_build_array(jsonb_build_object('room', jsonb_build_object('owner', $1::text))) AS grant
		) deleted WHERE t.payload->>'leader' = $1 OR t.payload->'grants' @> deleted.grant
		OR t.payload->'members' @> jsonb_build_array(jsonb_build_object('account_id', $1::text))
		OR EXISTS (SELECT 1 FROM match_ticket_members m WHERE m.account_id = $1 AND m.ticket_id = t.id)
		ORDER BY t.id FOR UPDATE OF t`, account)
	if err != nil {
		return err
	}
	var tickets []retiringTicket
	for rows.Next() {
		var ticket retiringTicket
		if err := rows.Scan(&ticket.id, &ticket.state, &ticket.mode, &ticket.batch, &ticket.active, &ticket.payload, &ticket.ownedRoom); err != nil {
			rows.Close()
			return err
		}
		tickets = append(tickets, ticket)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ticket := range tickets {
		if err := retireAccountTicket(ctx, tx, account, ticket); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE match_tickets SET payload = payload - 'confirmation_declined_by'
		WHERE payload->>'confirmation_declined_by' = $1`, account)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM live_topics WHERE topic = $1`, Topic(account))
	return err
}

func retireAccountTicket(ctx context.Context, tx *sql.Tx, account string, ticket retiringTicket) error {
	switch ticket.state {
	case "allocating":
		if ticket.active {
			return ErrBusy
		}
		// An expired allocation may still be issuing reservations. The mode
		// gate is nonblocking because its holder can also need the shared gate.
		if err := tryLockRetiringModeTx(ctx, tx, ticket.mode); err != nil {
			return err
		}
	case "matched":
		if ticket.active && !ticket.ownedRoom {
			kept, err := preserveRemainingGrants(ctx, tx, account, ticket)
			if err != nil || kept {
				return err
			}
		}
	}
	if err := publishRetirement(ctx, tx, ticket.id, ticket.batch, ticket.state); err != nil {
		return err
	}
	switch ticket.state {
	case "confirming", "preparing":
		// Tickets with a now-invalid roster will be removed. Unaffected peers
		// can return to their original queue position without placing again.
		if err := requeueBatchTx(ctx, tx, ticket.batch, ticket.state, ticket.id, []string{"confirmation_next_state", "room_plan"}); err != nil {
			return err
		}
	case "allocating":
		if _, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'failed' WHERE batch_id = $1 AND match_state = 'allocating'`, ticket.batch); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM match_tickets WHERE id = $1`, ticket.id)
	return err
}

func publishRetirement(ctx context.Context, tx *sql.Tx, id, batch, state string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO live_topics (topic)
		SELECT $4::text || m.account_id FROM match_ticket_members m JOIN match_tickets t ON t.id = m.ticket_id
		WHERE t.id = $1 OR (t.batch_id = $2 AND t.match_state = $3 AND $3 IN ('confirming', 'preparing', 'allocating'))
		ORDER BY m.account_id ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, id, batch, state, topicPrefix)
	return err
}

func preserveRemainingGrants(ctx context.Context, tx *sql.Tx, account string, ticket retiringTicket) (bool, error) {
	var data TicketData
	if err := json.Unmarshal(ticket.payload, &data); err != nil {
		return false, err
	}
	if len(data.Grants) != len(data.Members) {
		return false, errors.New("invalid stored matchmaking grants")
	}
	slot := -1
	for i, member := range data.Members {
		if member.Account == account {
			slot = i
			break
		}
	}
	if slot < 0 || len(data.Members) == 1 {
		return false, nil
	}
	data.Members = append(data.Members[:slot], data.Members[slot+1:]...)
	data.Grants = append(data.Grants[:slot], data.Grants[slot+1:]...)
	if data.Leader == account {
		data.Leader = data.Members[0].Account
		data.Request = Request{Mode: data.Request.Mode, PartyID: data.Request.PartyID, RoomID: data.Request.RoomID,
			CharacterID: data.Members[0].Character}
		data.RoomPlan = nil
		data.LowLevel, data.HighLevel = 0, 0
	}
	body, err := json.Marshal(data)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE match_tickets SET payload = $2 WHERE id = $1`, ticket.id, body); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM match_ticket_members WHERE ticket_id = $1 AND account_id = $2`, ticket.id, account); err != nil {
		return false, err
	}
	// The unique (ticket, slot) index sees each update immediately. Shift
	// slots into the new gap in ascending order, without recreating any seat.
	for next := slot; next < len(data.Members); next++ {
		if _, err := tx.ExecContext(ctx, `UPDATE match_ticket_members SET slot = $2 WHERE ticket_id = $1 AND slot = $2 + 1`, ticket.id, next); err != nil {
			return false, err
		}
	}
	return true, publishRetirement(ctx, tx, ticket.id, "", "matched")
}
