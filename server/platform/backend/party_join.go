package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

const maxPartyApplicationsPerAccount = 8

var errPartyJoinNeedsMatchGate = errors.New("party join requires roster coordination")

type PartyJoinRequest struct {
	ID          string    `json:"id"`
	PartyID     string    `json:"party_id"`
	AccountID   string    `json:"account_id"`
	DisplayName string    `json:"display_name"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type PartyJoinResult struct {
	State   string            `json:"state"`
	Party   *Party            `json:"party,omitempty"`
	Request *PartyJoinRequest `json:"request,omitempty"`
}

func (m *Matchmaker) JoinParty(ctx context.Context, partyID, account string) (PartyJoinResult, error) {
	if !ValidKey(partyID, 64) || !ValidKey(account, 64) {
		return PartyJoinResult{}, ErrInvalid
	}
	result, err := m.store.joinParty(ctx, partyID, account, false)
	if errors.Is(err, errPartyJoinNeedsMatchGate) {
		err = m.withEditableParty(ctx, partyID, func() error {
			var editErr error
			result, editErr = m.store.joinParty(ctx, partyID, account, true)
			return editErr
		})
	}
	if err == nil && result.State == "joined" {
		result.Party, err = m.store.PartyFor(ctx, account)
		if err == nil && (result.Party == nil || result.Party.ID != partyID) {
			err = ErrConflict
		}
	}
	return result, err
}

func (s *Store) joinParty(ctx context.Context, partyID, account string, canEditRoster bool) (PartyJoinResult, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (PartyJoinResult, error) {
		var leader string
		var capacity int
		var policy PartyJoinPolicy
		err := tx.QueryRowContext(ctx, `SELECT leader_id, capacity, join_policy FROM parties WHERE id = $1 FOR UPDATE`,
			partyID).Scan(&leader, &capacity, &policy)
		if IsMissing(err) {
			err = ErrNotFound
		}
		if err != nil {
			return PartyJoinResult{}, err
		}
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT party_id FROM party_members WHERE account_id = $1`, account).Scan(&existing)
		if err == nil {
			if existing == partyID {
				return PartyJoinResult{State: "joined"}, nil
			}
			return PartyJoinResult{}, ErrConflict
		}
		if !IsMissing(err) {
			return PartyJoinResult{}, err
		}
		switch policy {
		case PartyInviteOnly:
			return PartyJoinResult{}, ErrForbidden
		case PartyOpen:
			if !canEditRoster {
				return PartyJoinResult{}, errPartyJoinNeedsMatchGate
			}
			if err := checkPartyCapacity(ctx, tx, partyID, capacity); err != nil {
				return PartyJoinResult{}, err
			}
			if err := verifyPartyApplicant(ctx, tx, partyID, leader, account); err != nil {
				return PartyJoinResult{}, err
			}
			if err := addPartyMember(ctx, tx, partyID, account); err != nil {
				return PartyJoinResult{}, err
			}
			return PartyJoinResult{State: "joined"}, cancelPartyQueue(ctx, tx, partyID)
		case PartyApproval:
			if err := verifyPartyApplicant(ctx, tx, partyID, leader, account); err != nil {
				return PartyJoinResult{}, err
			}
			request, err := requestPartyApproval(ctx, tx, partyID, capacity, leader, account)
			return PartyJoinResult{State: "pending", Request: &request}, err
		default:
			return PartyJoinResult{}, ErrInvalid
		}
	})
}

func verifyPartyApplicant(ctx context.Context, tx *sql.Tx, partyID, leader, account string) error {
	pair := orderedPair(leader, account)
	if err := lockAccounts(ctx, tx, pair.first, pair.second); err != nil {
		return err
	}
	var active, member, blocked bool
	err := tx.QueryRowContext(ctx, `SELECT
			(a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
			AND (l.banned_until IS NULL OR l.banned_until <= statement_timestamp()),
		EXISTS (SELECT 1 FROM party_members WHERE account_id = a.id),
		EXISTS (SELECT 1 FROM party_members peer JOIN account_blocks b
			ON (b.blocker_id = a.id AND b.target_id = peer.account_id)
			OR (b.target_id = a.id AND b.blocker_id = peer.account_id)
			WHERE peer.party_id = $1)
		FROM accounts a JOIN accounts l ON l.id = $2 WHERE a.id = $3`, partyID, leader, account).Scan(&active, &member, &blocked)
	if err != nil {
		return err
	}
	if !active || blocked {
		return ErrForbidden
	}
	if member {
		return ErrConflict
	}
	return nil
}

func requestPartyApproval(ctx context.Context, tx *sql.Tx, partyID string, capacity int, leader, account string) (PartyJoinRequest, error) {
	item := PartyJoinRequest{PartyID: partyID, AccountID: account}
	err := tx.QueryRowContext(ctx, `SELECT r.id, a.display_name, r.created_at, r.expires_at
		FROM party_join_requests r JOIN accounts a ON a.id = r.account_id
		WHERE r.party_id = $1 AND r.account_id = $2 AND r.expires_at > statement_timestamp()`, partyID, account).
		Scan(&item.ID, &item.DisplayName, &item.CreatedAt, &item.ExpiresAt)
	if !IsMissing(err) {
		return item, err
	}
	if err := checkPartyCapacity(ctx, tx, partyID, capacity); err != nil {
		return PartyJoinRequest{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM party_join_requests WHERE party_id = $1 AND expires_at <= statement_timestamp()`, partyID); err != nil {
		return PartyJoinRequest{}, err
	}
	var partyPending, accountPending int
	err = tx.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM party_join_requests WHERE party_id = $1),
		(SELECT COUNT(*) FROM party_join_requests WHERE account_id = $2 AND expires_at > statement_timestamp()),
		display_name, statement_timestamp() FROM accounts WHERE id = $3`, partyID, account, account).
		Scan(&partyPending, &accountPending, &item.DisplayName, &item.CreatedAt)
	if err != nil {
		return PartyJoinRequest{}, err
	}
	if partyPending >= capacity || accountPending >= maxPartyApplicationsPerAccount {
		return PartyJoinRequest{}, netcode.ErrRoomBusy
	}
	item.ID, item.ExpiresAt = rand.Text(), item.CreatedAt.Add(5*time.Minute)
	if _, err := tx.ExecContext(ctx, `INSERT INTO party_join_requests (id, party_id, account_id, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5)`, item.ID, partyID, account, item.CreatedAt, item.ExpiresAt); err != nil {
		return PartyJoinRequest{}, err
	}
	return item, inbox.NotifyTx(ctx, tx, leader, "party-join/"+item.ID, "party_join_request", partyJoinNotice(item))
}

func partyJoinNotice(item PartyJoinRequest) map[string]string {
	return map[string]string{"party_id": item.PartyID, "request_id": item.ID, "account_id": item.AccountID}
}

func clearPartyApplications(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM party_join_requests WHERE account_id = $1`, account)
	return err
}

func addPartyMember(ctx context.Context, tx *sql.Tx, partyID, account string) error {
	// A pending solo search no longer represents this player's intention.
	// Already issued game tickets remain valid, and allocating searches
	// must settle before a roster change can commit.
	var id, state string
	err := tx.QueryRowContext(ctx, `SELECT t.id, t.match_state FROM match_ticket_members m
		JOIN match_tickets t ON t.id = m.ticket_id
		WHERE m.account_id = $1 AND t.expires_at > statement_timestamp()`, account).Scan(&id, &state)
	if err != nil && !IsMissing(err) {
		return err
	}
	switch state {
	case "confirming", "preparing", "allocating":
		return netcode.ErrRoomBusy
	case "queued":
		if _, err := tx.ExecContext(ctx, `DELETE FROM match_tickets WHERE id = $1 AND match_state = 'queued'`, id); err != nil {
			return err
		}
		if err := markLive(ctx, tx, matchmaking.Topic(account)); err != nil {
			return err
		}
	}
	if err := insertPartyMember(ctx, tx, partyID, account); err != nil {
		return err
	}
	if err := publishPartyChange(ctx, tx, partyID); err != nil {
		return err
	}
	return clearPartyApplications(ctx, tx, account)
}

func (s *Store) PartyJoinRequests(ctx context.Context, partyID, actor string) ([]PartyJoinRequest, error) {
	return InTx(ctx, s, func(tx *sql.Tx) ([]PartyJoinRequest, error) {
		leader, _, err := lockParty(ctx, tx, partyID)
		if err != nil {
			return nil, err
		}
		if leader != actor {
			return nil, ErrForbidden
		}
		rows, err := tx.QueryContext(ctx, `SELECT r.id, r.account_id, a.display_name, r.created_at, r.expires_at
			FROM party_join_requests r JOIN accounts a ON a.id = r.account_id
			WHERE r.party_id = $1 AND r.expires_at > statement_timestamp() ORDER BY r.created_at, r.id`, partyID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		list := make([]PartyJoinRequest, 0)
		for rows.Next() {
			item := PartyJoinRequest{PartyID: partyID}
			if err := rows.Scan(&item.ID, &item.AccountID, &item.DisplayName, &item.CreatedAt, &item.ExpiresAt); err != nil {
				return nil, err
			}
			list = append(list, item)
		}
		return list, rows.Err()
	})
}

func (m *Matchmaker) AcceptPartyJoin(ctx context.Context, partyID, leader, requestID string) error {
	if !ValidKey(requestID, 64) {
		return ErrInvalid
	}
	return m.changePartyAsLeader(ctx, partyID, leader, func(tx *sql.Tx) error {
		var policy PartyJoinPolicy
		var capacity int
		if err := tx.QueryRowContext(ctx, `SELECT join_policy, capacity FROM parties WHERE id = $1`, partyID).Scan(&policy, &capacity); err != nil {
			return err
		}
		if policy != PartyApproval {
			return ErrForbidden
		}
		item, err := readPartyApplication(ctx, tx, partyID, requestID)
		if err != nil {
			return err
		}
		if err := checkPartyCapacity(ctx, tx, partyID, capacity); err != nil {
			return err
		}
		if err := verifyPartyApplicant(ctx, tx, partyID, leader, item.AccountID); err != nil {
			return err
		}
		// Other party operations can clear this player's applications while
		// the account lock is contested. Recheck the ID and expiry.
		if _, err := readPartyApplication(ctx, tx, partyID, requestID); err != nil {
			return err
		}
		if err := addPartyMember(ctx, tx, partyID, item.AccountID); err != nil {
			return err
		}
		return inbox.NotifyTx(ctx, tx, item.AccountID, "party-join-decision/"+item.ID, "party_join_accepted", partyJoinNotice(item))
	})
}

func (s *Store) RemovePartyJoinRequest(ctx context.Context, partyID, actor, requestID string) error {
	if !ValidKey(requestID, 64) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		leader, _, err := lockParty(ctx, tx, partyID)
		if err != nil {
			return struct{}{}, err
		}
		item, err := readPartyApplication(ctx, tx, partyID, requestID)
		if err != nil {
			return struct{}{}, err
		}
		if actor != leader && actor != item.AccountID {
			return struct{}{}, ErrForbidden
		}
		if err := lockAccounts(ctx, tx, item.AccountID); err != nil {
			return struct{}{}, err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM party_join_requests WHERE id = $1 AND party_id = $2
			AND expires_at > statement_timestamp()`, requestID, partyID)
		if err != nil {
			return struct{}{}, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return struct{}{}, err
		}
		if count == 0 {
			return struct{}{}, ErrNotFound
		}
		if actor == leader {
			if err := ensureUnblocked(ctx, tx, orderedPair(leader, item.AccountID)); err != nil {
				if errors.Is(err, ErrForbidden) {
					return struct{}{}, nil
				}
				return struct{}{}, err
			}
			return struct{}{}, inbox.NotifyTx(ctx, tx, item.AccountID, "party-join-decision/"+item.ID, "party_join_rejected", partyJoinNotice(item))
		}
		return struct{}{}, nil
	})
	return err
}

func readPartyApplication(ctx context.Context, tx *sql.Tx, partyID, requestID string) (PartyJoinRequest, error) {
	item := PartyJoinRequest{ID: requestID, PartyID: partyID}
	err := tx.QueryRowContext(ctx, `SELECT account_id FROM party_join_requests
		WHERE id = $1 AND party_id = $2 AND expires_at > statement_timestamp()`, requestID, partyID).Scan(&item.AccountID)
	if IsMissing(err) {
		err = ErrNotFound
	}
	return item, err
}

func (s *Store) prunePartyApplications(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM party_join_requests WHERE id IN (
		SELECT id FROM party_join_requests WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at, id LIMIT 128 FOR UPDATE SKIP LOCKED
	)`)
	return err
}
