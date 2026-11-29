package backend

import (
	"context"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

type SocialRelation = relationships.SocialRelation
type SocialRelationPage = relationships.SocialRelationPage
type FriendSuggestionPage = relationships.FriendSuggestionPage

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

func readSocialRelations(ctx context.Context, db relationships.Queryer, account, state, after string, limit int,
	includeOwnedMetadata bool) (SocialRelationPage, error) {
	page, err := relationships.ListRelations(ctx, db, account, state, after, limit, includeOwnedMetadata)
	return page, relationshipError(err)
}

func (s *Store) FriendSuggestions(ctx context.Context, viewer, after string, limit int) (FriendSuggestionPage, error) {
	page, err := relationships.FriendSuggestions(ctx, s.db, viewer, after, limit)
	return page, relationshipError(err)
}
