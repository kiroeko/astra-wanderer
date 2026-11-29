package matchmaking

import (
	"context"
	"database/sql"
)

// PreparePartyJoinTx settles the joining player's incompatible pending search.
// The caller holds the shared matchmaking gate through the roster commit.
func PreparePartyJoinTx(ctx context.Context, tx *sql.Tx, account string) error {
	// A pending solo search no longer represents this player's intention.
	// Already issued game tickets remain valid, and allocating searches
	// must settle before a roster change can commit.
	var id, state string
	err := tx.QueryRowContext(ctx, `SELECT t.id, t.match_state FROM match_ticket_members m
		JOIN match_tickets t ON t.id = m.ticket_id
		WHERE m.account_id = $1 AND t.expires_at > statement_timestamp()`, account).Scan(&id, &state)
	if err != nil && !isMissing(err) {
		return err
	}
	switch state {
	case "confirming", "preparing", "allocating":
		return ErrBusy
	case "queued":
		if _, err := tx.ExecContext(ctx, `DELETE FROM match_tickets WHERE id = $1 AND match_state = 'queued'`, id); err != nil {
			return err
		}
		if err := notifyMatchAccount(ctx, tx, account); err != nil {
			return err
		}
	}
	return nil
}

// CancelPartyQueueTx withdraws a queued search invalidated by a roster change.
// The caller holds the shared matchmaking gate and the party write lock.
func CancelPartyQueueTx(ctx context.Context, tx *sql.Tx, party string) error {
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
		if err := notifyMatchAccount(ctx, tx, account); err != nil {
			return err
		}
	}
	return nil
}
