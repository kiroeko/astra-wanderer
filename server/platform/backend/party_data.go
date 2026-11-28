package backend

import (
	"context"
	"database/sql"
	"math"
)

const (
	maxPartyDataBytes    = 4096
	maxPartyDataRate     = 16
	maxPartyDataRetained = 64
	maxPartyDataRead     = 24
)

type PartyDataSend struct {
	OpCode int64  `json:"op_code"`
	Data   []byte `json:"data"`
}

type PartyData struct {
	PartyID         string `json:"party_id"`
	Sequence        uint64 `json:"sequence"`
	SenderAccountID string `json:"sender_account_id"`
	PartyDataSend
}

// SendPartyData publishes a short-lived message for other current game
// sessions in the party. It shares the party row lock with roster edits.
func (s *Store) SendPartyData(ctx context.Context, user Identity, partyID string, body PartyDataSend) error {
	if !ValidKey(partyID, 64) || len(body.Data) > maxPartyDataBytes {
		return ErrInvalid
	}
	if body.Data == nil {
		body.Data = []byte{}
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		var head uint64
		var member bool
		err := tx.QueryRowContext(ctx, `SELECT p.relay_sequence, EXISTS (
			SELECT 1 FROM party_members m WHERE m.party_id = p.id AND m.account_id = ?)
			FROM parties p WHERE p.id = ? FOR UPDATE`, user.ID, partyID).Scan(&head, &member)
		if IsMissing(err) || err == nil && !member {
			return struct{}{}, ErrForbidden
		}
		if err != nil {
			return struct{}{}, err
		}
		if err := checkPresenceSession(ctx, tx, user); err != nil {
			return struct{}{}, err
		}
		var recent int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM party_data_messages
			WHERE party_id = ? AND created_at > UTC_TIMESTAMP(6) - INTERVAL 1 SECOND`, partyID).Scan(&recent)
		if err != nil {
			return struct{}{}, err
		}
		if recent >= maxPartyDataRate || head == math.MaxUint64 {
			return struct{}{}, errRateLimited
		}
		sequence := head + 1
		if _, err := tx.ExecContext(ctx, `INSERT INTO party_data_messages
			(party_id, sequence, sender_account_id, sender_session_id, op_code, payload) VALUES (?, ?, ?, ?, ?, ?)`,
			partyID, sequence, user.ID, user.SessionID, body.OpCode, body.Data); err != nil {
			return struct{}{}, err
		}
		if sequence > maxPartyDataRetained {
			if _, err := tx.ExecContext(ctx, `DELETE FROM party_data_messages WHERE party_id = ? AND sequence <= ?`,
				partyID, sequence-maxPartyDataRetained); err != nil {
				return struct{}{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE parties SET relay_sequence = ? WHERE id = ?`, sequence, partyID); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, publishPartyChange(ctx, tx, partyID)
	})
	return err
}

func (s *Store) prunePartyData(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM party_data_messages WHERE created_at <= UTC_TIMESTAMP(6) - INTERVAL 10 SECOND
		ORDER BY created_at LIMIT 256`)
	return err
}

func partyLiveTopic(account string) string { return "party:" + account }

func publishPartyChange(ctx context.Context, tx *sql.Tx, partyID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO live_topics (topic)
		SELECT CONCAT('party:', account_id) FROM party_members WHERE party_id = ? ORDER BY account_id
		ON DUPLICATE KEY UPDATE revision = revision + 1`, partyID)
	return err
}
