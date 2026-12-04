package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
)

type SocialRelation = relationships.SocialRelation
type SocialRelationPage = relationships.SocialRelationPage
type FriendSuggestionPage = relationships.FriendSuggestionPage

func readSocialRelations(ctx context.Context, db relationships.Queryer, account, state, after string, limit int,
	includeOwnedMetadata bool) (SocialRelationPage, error) {
	page, err := relationships.ListRelations(ctx, db, account, state, after, limit, includeOwnedMetadata, false)
	return page, relationshipError(err)
}
