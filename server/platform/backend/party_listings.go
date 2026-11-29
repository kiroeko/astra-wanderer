package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/parties"
)

type PartyJoinPolicy string

const (
	PartyInviteOnly PartyJoinPolicy = "invite"
	PartyApproval   PartyJoinPolicy = "approval"
	PartyOpen       PartyJoinPolicy = "open"
)

type PartySettings struct {
	JoinPolicy PartyJoinPolicy   `json:"join_policy"`
	Listed     bool              `json:"listed"`
	Labels     map[string]string `json:"labels,omitempty"`
}

type PartySettingsUpdate struct {
	JoinPolicy *PartyJoinPolicy  `json:"join_policy,omitempty"`
	Listed     *bool             `json:"listed,omitempty"`
	Labels     map[string]string `json:"labels"`
}

type PartyListing struct {
	ID          string            `json:"id"`
	LeaderID    string            `json:"leader_id"`
	Capacity    int               `json:"capacity"`
	MemberCount int               `json:"member_count"`
	JoinPolicy  PartyJoinPolicy   `json:"join_policy"`
	Labels      map[string]string `json:"labels,omitempty"`
}

type PartyDirectoryPage struct {
	Parties []PartyListing `json:"parties"`
	Next    string         `json:"next,omitempty"`
}

type PartyDirectoryQuery struct {
	After      string
	Limit      int
	MinSeats   int
	JoinPolicy PartyJoinPolicy
	Labels     map[string]string
}

func validPartyPolicy(policy PartyJoinPolicy) bool {
	return policy == PartyInviteOnly || policy == PartyApproval || policy == PartyOpen
}

func validPartyLabels(labels map[string]string) bool {
	if len(labels) > roomdirectory.MaxRoomLabels {
		return false
	}
	for key, value := range labels {
		if !roomdirectory.ValidLabelKey(key) || !ValidKey(value, 48) {
			return false
		}
	}
	return true
}

func encodePartyLabels(labels map[string]string) (string, error) {
	if labels == nil {
		return "{}", nil
	}
	data, err := json.Marshal(labels)
	return string(data), err
}

func (s *Store) UpdatePartySettings(ctx context.Context, partyID, actor string, update PartySettingsUpdate) error {
	if update.JoinPolicy == nil && update.Listed == nil && update.Labels == nil ||
		update.JoinPolicy != nil && !validPartyPolicy(*update.JoinPolicy) || !validPartyLabels(update.Labels) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		var leader string
		var settings PartySettings
		var labels []byte
		err := tx.QueryRowContext(ctx, `SELECT leader_id, join_policy, listed, labels
			FROM parties WHERE id = $1 FOR UPDATE`, partyID).Scan(&leader, &settings.JoinPolicy, &settings.Listed, &labels)
		if IsMissing(err) {
			err = ErrNotFound
		}
		if err != nil {
			return struct{}{}, err
		}
		if leader != actor {
			return struct{}{}, ErrForbidden
		}
		oldPolicy := settings.JoinPolicy
		if update.JoinPolicy != nil {
			settings.JoinPolicy = *update.JoinPolicy
		}
		if update.Listed != nil {
			settings.Listed = *update.Listed
		}
		if update.Labels != nil {
			encoded, err := encodePartyLabels(update.Labels)
			if err != nil {
				return struct{}{}, err
			}
			labels = []byte(encoded)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE parties SET join_policy = $1, listed = $2, labels = $3::jsonb WHERE id = $4`,
			settings.JoinPolicy, settings.Listed, string(labels), partyID); err != nil {
			return struct{}{}, err
		}
		if oldPolicy == PartyApproval && settings.JoinPolicy != PartyApproval {
			if _, err := tx.ExecContext(ctx, `DELETE FROM party_join_requests WHERE party_id = $1`, partyID); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, parties.PublishChangeTx(ctx, tx, partyID)
	})
	return err
}

func readPartyDirectoryQuery(values url.Values) (PartyDirectoryQuery, error) {
	query := PartyDirectoryQuery{
		After: values.Get("after"), Limit: 50, JoinPolicy: PartyJoinPolicy(values.Get("join_policy")),
		Labels: make(map[string]string),
	}
	for name, value := range values {
		if key, ok := strings.CutPrefix(name, "label."); ok {
			if len(value) != 1 {
				return PartyDirectoryQuery{}, ErrInvalid
			}
			query.Labels[key] = value[0]
		}
	}
	for _, field := range []struct {
		name  string
		value *int
	}{
		{"limit", &query.Limit}, {"min_seats", &query.MinSeats},
	} {
		if raw, present := values[field.name]; present {
			if len(raw) != 1 {
				return PartyDirectoryQuery{}, ErrInvalid
			}
			value, err := strconv.Atoi(raw[0])
			if err != nil || field.name == "limit" && value == 0 {
				return PartyDirectoryQuery{}, ErrInvalid
			}
			*field.value = value
		}
	}
	return query, nil
}

func (s *Store) ListParties(ctx context.Context, viewer string, query PartyDirectoryQuery) (PartyDirectoryPage, error) {
	if query.Limit == 0 {
		query.Limit = 50
	}
	if !ValidKey(viewer, 64) || query.After != "" && !ValidKey(query.After, 64) || query.Limit < 1 || query.Limit > 100 ||
		query.MinSeats < 0 || query.MinSeats > 8 || query.JoinPolicy != "" && !validPartyPolicy(query.JoinPolicy) ||
		!validPartyLabels(query.Labels) {
		return PartyDirectoryPage{}, ErrInvalid
	}
	const members = `(SELECT COUNT(*) FROM party_members m WHERE m.party_id = p.id)`
	statement := `SELECT p.id, p.leader_id, p.capacity, p.join_policy, p.labels, ` + members + `
		FROM parties p JOIN accounts a ON a.id = p.leader_id
		WHERE p.listed = TRUE AND p.id > $1 AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
		AND NOT EXISTS (SELECT 1 FROM party_members peer JOIN account_blocks b
			ON (b.blocker_id = $2 AND b.target_id = peer.account_id)
			OR (b.target_id = $2 AND b.blocker_id = peer.account_id)
			WHERE peer.party_id = p.id)`
	args := []any{query.After, viewer}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if query.JoinPolicy != "" {
		statement += ` AND p.join_policy = ` + bind(query.JoinPolicy)
	}
	if query.MinSeats > 0 {
		statement += ` AND p.capacity - ` + members + ` >= ` + bind(query.MinSeats)
	}
	for _, key := range slices.Sorted(maps.Keys(query.Labels)) {
		statement += ` AND (p.labels->>` + bind(key) + `::text) COLLATE "C" = ` + bind(query.Labels[key])
	}
	statement += ` ORDER BY p.id LIMIT ` + bind(query.Limit+1)
	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return PartyDirectoryPage{}, err
	}
	defer rows.Close()
	page := PartyDirectoryPage{Parties: make([]PartyListing, 0)}
	for rows.Next() {
		var item PartyListing
		var labels []byte
		if err := rows.Scan(&item.ID, &item.LeaderID, &item.Capacity, &item.JoinPolicy, &labels, &item.MemberCount); err != nil {
			return PartyDirectoryPage{}, err
		}
		if err := json.Unmarshal(labels, &item.Labels); err != nil {
			return PartyDirectoryPage{}, err
		}
		if len(page.Parties) == query.Limit {
			page.Next = page.Parties[len(page.Parties)-1].ID
			break
		}
		page.Parties = append(page.Parties, item)
	}
	return page, rows.Err()
}
