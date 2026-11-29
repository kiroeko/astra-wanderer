package backend

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func (m *Matchmaker) TransferPartyLeadership(ctx context.Context, party, leader, next string) error {
	if !ValidKey(next, 64) || next == leader {
		return ErrInvalid
	}
	return m.changePartyAsLeader(ctx, party, leader, func(tx *sql.Tx) error {
		var member string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM party_members WHERE party_id = $1 AND account_id = $2`,
			party, next).Scan(&member)
		if IsMissing(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE parties SET leader_id = $1 WHERE id = $2`, next, party)
		return err
	})
}

func (m *Matchmaker) RemovePartyMember(ctx context.Context, party, leader, member string) error {
	if !ValidKey(member, 64) || member == leader {
		return ErrInvalid
	}
	return m.changePartyAsLeader(ctx, party, leader, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM party_members WHERE party_id = $1 AND account_id = $2`, party, member)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM party_invites WHERE party_id = $1 AND target_id = $2`, party, member)
		return err
	})
}

func (m *Matchmaker) CloseParty(ctx context.Context, party, leader string) error {
	return m.changePartyAsLeader(ctx, party, leader, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM parties WHERE id = $1`, party)
		return err
	})
}

func (m *Matchmaker) changePartyAsLeader(ctx context.Context, party, account string, change func(*sql.Tx) error) error {
	if !ValidKey(party, 64) || !ValidKey(account, 64) {
		return ErrInvalid
	}
	return m.withEditableParty(ctx, party, func() error {
		_, err := InTx(ctx, m.store, func(tx *sql.Tx) (struct{}, error) {
			leader, _, err := lockParty(ctx, tx, party)
			if err != nil {
				return struct{}{}, err
			}
			if leader != account {
				return struct{}{}, ErrForbidden
			}
			if err := publishPartyChange(ctx, tx, party); err != nil {
				return struct{}{}, err
			}
			if err := change(tx); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, cancelPartyQueue(ctx, tx, party)
		})
		return err
	})
}

func cancelPartyQueue(ctx context.Context, tx *sql.Tx, party string) error {
	rows, err := tx.QueryContext(ctx, `SELECT m.account_id FROM match_tickets t
		JOIN match_ticket_members m ON m.ticket_id = t.id
		WHERE t.party_id = $1 AND t.match_state = 'queued' ORDER BY m.account_id`, party)
	if err != nil {
		return err
	}
	defer rows.Close()
	var accounts []string
	for rows.Next() {
		var account string
		if err := rows.Scan(&account); err != nil {
			return err
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(accounts) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM match_tickets WHERE party_id = $1 AND match_state = 'queued'`, party); err != nil {
		return err
	}
	for _, account := range accounts {
		if err := markLive(ctx, tx, matchmaking.Topic(account)); err != nil {
			return err
		}
	}
	return nil
}
