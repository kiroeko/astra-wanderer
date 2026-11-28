package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"
)

type SocialRelation struct {
	Account   PublicAccount   `json:"account"`
	State     string          `json:"state"`
	CreatedAt time.Time       `json:"created_at"`
	RequestID string          `json:"request_id,omitempty"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
}

type SocialRelationPage struct {
	Relations  []SocialRelation `json:"relations"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

type FriendSuggestionPage struct {
	Suggestions []PublicAccount `json:"suggestions"`
	NextCursor  string          `json:"next_cursor,omitempty"`
}

type socialRelationReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (a *API) registerSocialDirectoryRoutes() {
	a.Protect("GET /v1/social/relations", a.listSocialRelations)
	a.Protect("GET /v1/social/friends/suggestions", a.listFriendSuggestions)
}

func (a *API) listSocialRelations(w http.ResponseWriter, r *http.Request, viewer Identity) error {
	query, limit, err := keysetPageQuery(r, "state")
	if err != nil {
		return err
	}
	input := SocialRelationHookInput{PageHookInput: PageHookInput{Cursor: query.Get("after"), Limit: limit}, State: query.Get("state")}
	page, err := runGameREST(a, r, viewer, "social.relations.list", input,
		func(ctx context.Context, projected SocialRelationHookInput) (SocialRelationPage, error) {
			return a.store.SocialRelations(ctx, viewer.ID, projected.State, projected.Cursor, projected.Limit)
		})
	return Respond(w, page, err)
}

func (a *API) listFriendSuggestions(w http.ResponseWriter, r *http.Request, viewer Identity) error {
	query, limit, err := keysetPageQuery(r)
	if err != nil {
		return err
	}
	input := PageHookInput{Cursor: query.Get("after"), Limit: limit}
	page, err := runGameREST(a, r, viewer, "social.friends.suggestions", input,
		func(ctx context.Context, projected PageHookInput) (FriendSuggestionPage, error) {
			return a.store.FriendSuggestions(ctx, viewer.ID, projected.Cursor, projected.Limit)
		})
	return Respond(w, page, err)
}

// SocialRelations lists one category of relationships from the account's perspective.
func (s *Store) SocialRelations(ctx context.Context, account, state, after string, limit int) (SocialRelationPage, error) {
	return readSocialRelations(ctx, s.db, account, state, after, limit, true)
}

func readSocialRelations(ctx context.Context, db socialRelationReader, account, state, after string, limit int,
	includeOwnedMetadata bool) (SocialRelationPage, error) {
	if !ValidKey(account, 64) || limit < 1 || limit > 100 {
		return SocialRelationPage{}, ErrInvalid
	}
	var edges string
	presence := "FALSE"
	switch state {
	case "friend":
		firstMetadata, secondMetadata := "NULL::jsonb", "NULL::jsonb"
		if includeOwnedMetadata {
			firstMetadata, secondMetadata = "first_metadata", "second_metadata"
		}
		edges = `SELECT second_id AS peer_id, created_at, ''::varchar AS request_id, ` + firstMetadata + ` AS metadata
			FROM friendships WHERE first_id = $1 AND second_id > $2
			UNION ALL SELECT first_id, created_at, ''::varchar, ` + secondMetadata + `
			FROM friendships WHERE second_id = $1 AND first_id > $2`
		presence = `(a.banned_until IS NULL OR a.banned_until <= statement_timestamp()) AND ` + onlineSQL
	case "incoming":
		edges = `SELECT sender_id AS peer_id, created_at, id AS request_id, NULL::jsonb AS metadata
			FROM friend_requests WHERE target_id = $1 AND sender_id > $2`
	case "outgoing":
		edges = `SELECT target_id AS peer_id, created_at, id AS request_id, NULL::jsonb AS metadata
			FROM friend_requests WHERE sender_id = $1 AND target_id > $2`
	case "blocked":
		edges = `SELECT target_id AS peer_id, created_at, ''::varchar AS request_id, NULL::jsonb AS metadata
			FROM account_blocks WHERE blocker_id = $1 AND target_id > $2`
	default:
		return SocialRelationPage{}, ErrInvalid
	}
	const relationScope = "social-relations:"
	scope := relationScope + account + ":" + state
	boundary, err := parseKeysetCursor(scope, after)
	if err != nil {
		return SocialRelationPage{}, err
	}
	rows, err := db.QueryContext(ctx, `SELECT a.id, a.display_name, `+presence+`, r.created_at, r.request_id, r.metadata
		FROM (SELECT * FROM (`+edges+`) edges ORDER BY peer_id LIMIT $3) r
		JOIN accounts a ON a.id = r.peer_id ORDER BY r.peer_id`, account, boundary, limit+1)
	if err != nil {
		return SocialRelationPage{}, err
	}
	defer rows.Close()
	page := SocialRelationPage{Relations: make([]SocialRelation, 0, limit)}
	for rows.Next() {
		if len(page.Relations) == limit {
			page.NextCursor = keysetCursor(scope, page.Relations[limit-1].Account.ID)
			break
		}
		item := SocialRelation{State: state}
		var metadata []byte
		if err := rows.Scan(&item.Account.ID, &item.Account.DisplayName, &item.Account.Online,
			&item.CreatedAt, &item.RequestID, &metadata); err != nil {
			return SocialRelationPage{}, err
		}
		item.Metadata = metadata
		page.Relations = append(page.Relations, item)
	}
	return page, rows.Err()
}

// FriendSuggestions returns public profiles discovered through the viewer's friends.
func (s *Store) FriendSuggestions(ctx context.Context, viewer, after string, limit int) (FriendSuggestionPage, error) {
	if !ValidKey(viewer, 64) || limit < 1 || limit > 100 {
		return FriendSuggestionPage{}, ErrInvalid
	}
	scope := "social-suggestions:" + viewer
	boundary, err := parseKeysetCursor(scope, after)
	if err != nil {
		return FriendSuggestionPage{}, err
	}
	// UNION deduplicates candidates before filtering and pagination. Both edge
	// directions use the leading account column of a friendship index.
	accounts, err := s.listAccounts(ctx, `WITH direct AS (
		SELECT second_id AS id FROM friendships WHERE first_id = $1
		UNION ALL SELECT first_id FROM friendships WHERE second_id = $1
	), candidates AS (
		SELECT f.second_id AS id FROM direct d JOIN friendships f ON f.first_id = d.id WHERE f.second_id > $2
		UNION SELECT f.first_id FROM direct d JOIN friendships f ON f.second_id = d.id WHERE f.first_id > $2
	)
	SELECT a.id, a.display_name, FALSE FROM candidates c JOIN accounts a ON a.id = c.id
	WHERE a.id <> $1 AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
	AND NOT EXISTS (SELECT 1 FROM direct d WHERE d.id = a.id)
	AND NOT EXISTS (SELECT 1 FROM friend_requests r WHERE (r.sender_id = $1 AND r.target_id = a.id)
		OR (r.sender_id = a.id AND r.target_id = $1))
	AND `+notBlockedSQL+` ORDER BY a.id LIMIT $3`, viewer, boundary, limit+1)
	if err != nil {
		return FriendSuggestionPage{}, err
	}
	page := FriendSuggestionPage{Suggestions: accounts}
	if len(accounts) > limit {
		page.Suggestions = accounts[:limit]
		page.NextCursor = keysetCursor(scope, accounts[limit-1].ID)
	}
	return page, nil
}
