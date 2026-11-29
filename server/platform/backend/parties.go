package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/parties"
)

type Party struct {
	ID       string        `json:"id"`
	LeaderID string        `json:"leader_id"`
	Capacity int           `json:"capacity"`
	Members  []PartyMember `json:"members"`
	PartySettings
}

type PartyMember struct {
	AccountID   string `json:"account_id"`
	DisplayName string `json:"display_name"`
	CharacterID string `json:"character_id"`
	Ready       bool   `json:"ready"`
	Online      bool   `json:"online"`
}

type PartyInvite struct {
	ID        string    `json:"id"`
	PartyID   string    `json:"party_id"`
	From      string    `json:"from"`
	FromName  string    `json:"from_name"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Store) PartyFor(ctx context.Context, accountID string) (*Party, error) {
	view, err := readPartyView(ctx, s.db, accountID)
	return view.party, err
}

type partyView struct {
	party    *Party
	instance string
	head     uint64
}

type partyQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readPartyView(ctx context.Context, db partyQuery, accountID string) (partyView, error) {
	rows, err := db.QueryContext(ctx, `SELECT p.id, p.leader_id, p.capacity, p.join_policy, p.listed, p.labels,
		p.relay_sequence, caller.member_instance, m.account_id, a.display_name,
		COALESCE(m.character_id, ''), m.ready, EXISTS (
			SELECT 1 FROM account_presence pr JOIN auth_sessions ss ON pr.session_id = ss.id
			WHERE pr.account_id = m.account_id AND pr.expires_at > statement_timestamp() AND ss.revoked_at IS NULL
			AND ss.access_expires > statement_timestamp())
		FROM party_members caller JOIN parties p ON caller.party_id = p.id JOIN party_members m ON m.party_id = p.id
		JOIN accounts a ON m.account_id = a.id WHERE caller.account_id = $1 ORDER BY m.joined_at, m.account_id`, accountID)
	if err != nil {
		return partyView{}, err
	}
	defer rows.Close()
	var view partyView
	for rows.Next() {
		if view.party == nil {
			view.party = new(Party)
		}
		party := view.party
		var member PartyMember
		var labels []byte
		if err := rows.Scan(&party.ID, &party.LeaderID, &party.Capacity, &party.JoinPolicy, &party.Listed, &labels,
			&view.head, &view.instance, &member.AccountID, &member.DisplayName, &member.CharacterID, &member.Ready, &member.Online); err != nil {
			return partyView{}, err
		}
		if party.Labels == nil {
			if err := json.Unmarshal(labels, &party.Labels); err != nil {
				return partyView{}, err
			}
		}
		party.Members = append(party.Members, member)
	}
	return view, rows.Err()
}

func (s *Store) CreateParty(ctx context.Context, owner string, capacity int) (*Party, error) {
	return s.CreatePartyWithSettings(ctx, owner, capacity, PartySettings{JoinPolicy: PartyInviteOnly})
}

func (s *Store) CreatePartyWithSettings(ctx context.Context, owner string, capacity int, settings PartySettings) (*Party, error) {
	if settings.JoinPolicy == "" {
		settings.JoinPolicy = PartyInviteOnly
	}
	if capacity < 2 || capacity > 8 || !validPartyPolicy(settings.JoinPolicy) || !validPartyLabels(settings.Labels) {
		return nil, ErrInvalid
	}
	labels, err := encodePartyLabels(settings.Labels)
	if err != nil {
		return nil, err
	}
	_, err = InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, owner); err != nil {
			return struct{}{}, err
		}
		id := rand.Text()
		if _, err := tx.ExecContext(ctx, `INSERT INTO parties (id, leader_id, capacity, join_policy, listed, labels)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb)`, id, owner, capacity, settings.JoinPolicy, settings.Listed, labels); err != nil {
			return struct{}{}, err
		}
		if err := insertPartyMember(ctx, tx, id, owner); err != nil {
			return struct{}{}, err
		}
		if err := parties.PublishChangeTx(ctx, tx, id); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, clearPartyApplications(ctx, tx, owner)
	})
	if err != nil {
		return nil, err
	}
	return s.PartyFor(ctx, owner)
}

func (s *Store) InviteParty(ctx context.Context, partyID, from, target string) (PartyInvite, error) {
	if !ValidKey(target, 64) || target == from {
		return PartyInvite{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (PartyInvite, error) {
		leader, capacity, err := lockParty(ctx, tx, partyID)
		if err != nil {
			return PartyInvite{}, err
		}
		if leader != from {
			return PartyInvite{}, ErrForbidden
		}
		if err := ensureUnblocked(ctx, tx, orderedPair(from, target)); err != nil {
			return PartyInvite{}, err
		}
		if err := checkPartyCapacity(ctx, tx, partyID, capacity); err != nil {
			return PartyInvite{}, err
		}
		var busy bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM party_members WHERE account_id = a.id)
			FROM accounts a WHERE a.id = $1 AND (banned_until IS NULL OR banned_until <= statement_timestamp())`, target).Scan(&busy)
		if IsMissing(err) {
			return PartyInvite{}, ErrNotFound
		}
		if err != nil {
			return PartyInvite{}, err
		}
		if busy {
			return PartyInvite{}, ErrConflict
		}
		invite := PartyInvite{ID: rand.Text(), PartyID: partyID, From: from,
			ExpiresAt: time.Now().UTC().Add(5 * time.Minute).Truncate(time.Microsecond)}
		_, err = tx.ExecContext(ctx, `INSERT INTO party_invites (id, party_id, inviter_id, target_id, expires_at)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (party_id, target_id) DO UPDATE
			SET id = EXCLUDED.id, inviter_id = EXCLUDED.inviter_id, expires_at = EXCLUDED.expires_at`,
			invite.ID, partyID, from, target, invite.ExpiresAt)
		if err != nil {
			return PartyInvite{}, err
		}
		return invite, inbox.NotifyTx(ctx, tx, target, "party-invite/"+invite.ID, "party_invite",
			map[string]string{"party_id": partyID, "invite_id": invite.ID, "account_id": from})
	})
}

func (s *Store) PartyInvites(ctx context.Context, accountID string) ([]PartyInvite, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.id, i.party_id, i.inviter_id, a.display_name, i.expires_at
		FROM party_invites i JOIN accounts a ON a.id = i.inviter_id WHERE i.target_id = $1
		AND i.expires_at > statement_timestamp() ORDER BY i.expires_at DESC LIMIT 50`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]PartyInvite, 0)
	for rows.Next() {
		var item PartyInvite
		if err := rows.Scan(&item.ID, &item.PartyID, &item.From, &item.FromName, &item.ExpiresAt); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

func (s *Store) AcceptPartyInvite(ctx context.Context, accountID, partyID, inviteID string) (*Party, error) {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		leader, capacity, err := lockParty(ctx, tx, partyID)
		if err != nil {
			return struct{}{}, err
		}
		if err := checkPartyCapacity(ctx, tx, partyID, capacity); err != nil {
			return struct{}{}, err
		}
		if err := verifyPartyApplicant(ctx, tx, partyID, leader, accountID); err != nil {
			return struct{}{}, err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM party_invites WHERE id = $1 AND party_id = $2 AND target_id = $3
			AND expires_at > statement_timestamp()`, inviteID, partyID, accountID)
		if err != nil {
			return struct{}{}, err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			if err == nil {
				err = ErrNotFound
			}
			return struct{}{}, err
		}
		if err := addPartyMember(ctx, tx, partyID, accountID); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, matchmaking.CancelPartyQueueTx(ctx, tx, partyID)
	})
	if err != nil {
		return nil, err
	}
	return s.PartyFor(ctx, accountID)
}

func (s *Store) DeclinePartyInvite(ctx context.Context, accountID, inviteID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM party_invites WHERE id = $1 AND target_id = $2`, inviteID, accountID)
	return err
}

func (s *Store) ReadyParty(ctx context.Context, accountID, partyID, characterID string, ready bool) error {
	if characterID != "" {
		if _, err := s.Character(ctx, accountID, characterID); err != nil {
			return err
		}
	} else if ready {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if _, _, err := lockParty(ctx, tx, partyID); err != nil {
			return struct{}{}, err
		}
		var member string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM party_members WHERE account_id = $1 AND party_id = $2`, accountID, partyID).Scan(&member)
		if IsMissing(err) {
			return struct{}{}, ErrForbidden
		}
		if err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE party_members SET character_id = NULLIF($1, ''), ready = $2 WHERE account_id = $3 AND party_id = $4`,
			characterID, ready, accountID, partyID)
		if err != nil {
			return struct{}{}, err
		}
		if err := parties.PublishChangeTx(ctx, tx, partyID); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, matchmaking.CancelPartyQueueTx(ctx, tx, partyID)
	})
	return err
}

func (s *Store) LeaveParty(ctx context.Context, accountID, partyID string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		leader, _, err := lockParty(ctx, tx, partyID)
		if err != nil {
			return struct{}{}, err
		}
		if err := parties.PublishChangeTx(ctx, tx, partyID); err != nil {
			return struct{}{}, err
		}
		deleted, err := tx.ExecContext(ctx, `DELETE FROM party_members WHERE party_id = $1 AND account_id = $2`, partyID, accountID)
		if err != nil {
			return struct{}{}, err
		}
		count, err := deleted.RowsAffected()
		if err != nil {
			return struct{}{}, err
		}
		if count == 0 {
			return struct{}{}, ErrForbidden
		}
		if err := matchmaking.CancelPartyQueueTx(ctx, tx, partyID); err != nil {
			return struct{}{}, err
		}
		if leader != accountID {
			return struct{}{}, nil
		}
		var successor string
		err = tx.QueryRowContext(ctx, `SELECT account_id FROM party_members WHERE party_id = $1 ORDER BY joined_at, account_id LIMIT 1`, partyID).Scan(&successor)
		if IsMissing(err) {
			_, err = tx.ExecContext(ctx, `DELETE FROM parties WHERE id = $1`, partyID)
		} else if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE parties SET leader_id = $1 WHERE id = $2`, successor, partyID)
		}
		return struct{}{}, err
	})
	return err
}

func insertPartyMember(ctx context.Context, tx *sql.Tx, partyID, account string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO party_members (party_id, account_id, member_instance) VALUES ($1, $2, $3)`,
		partyID, account, rand.Text())
	return DuplicateRecord(err)
}

func lockParty(ctx context.Context, tx *sql.Tx, partyID string) (string, int, error) {
	var leader string
	var capacity int
	err := tx.QueryRowContext(ctx, `SELECT leader_id, capacity FROM parties WHERE id = $1 FOR UPDATE`, partyID).Scan(&leader, &capacity)
	if IsMissing(err) {
		err = ErrNotFound
	}
	return leader, capacity, err
}

func checkPartyCapacity(ctx context.Context, tx *sql.Tx, partyID string, capacity int) error {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM party_members WHERE party_id = $1`, partyID).Scan(&count); err != nil {
		return err
	}
	if count >= capacity {
		return ErrConflict
	}
	return nil
}
