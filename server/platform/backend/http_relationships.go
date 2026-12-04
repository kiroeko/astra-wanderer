package backend

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	relationshiphttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/relationships"
)

type PlayerFriendPolicy struct {
	CheckAccess     func(context.Context, string) error
	CheckRemoval    func(context.Context, *sql.Tx, string) error
	RequireLiveSeat bool
}

func (a *API) protectFriends(pattern string, handler httpapi.AccountEndpoint) {
	a.Protect(pattern, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := a.checkFriendAccess(r.Context(), user.ID); err != nil {
			return err
		}
		return handler(w, r, user)
	})
}

func (a *API) checkFriendAccess(ctx context.Context, account string) error {
	if a.friends.CheckAccess == nil {
		return nil
	}
	return a.friends.CheckAccess(ctx, account)
}

func (a *API) registerSocialRoutes(allowBlocking bool) error {
	player := a.store.Social.WithPlayerPolicy(a.friends.CheckRemoval, a.friends.RequireLiveSeat)
	if err := relationshiphttp.RegisterPlayer(a.protectFriends, player, relationshiphttp.PlayerOperations{
		Lookup:       bindGameOperation[SocialBatchInput, []PublicAccount](a, "social.accounts.lookup"),
		Search:       bindGameOperation[SocialSearchHookInput, []PublicAccount](a, "social.accounts.search"),
		Friends:      bindGameOperation[EmptyOperationInput, []PublicAccount](a, "social.friends.list"),
		Requests:     bindGameOperation[EmptyOperationInput, []FriendRequest](a, "social.friends.requests"),
		Blocks:       bindGameOperation[EmptyOperationInput, []PublicAccount](a, "social.blocks.list"),
		RequestBatch: bindGameChange[SocialBatchInput](a, "social.friends.request_batch"),
		RemoveBatch:  bindGameChange[SocialBatchInput](a, "social.friends.remove_batch"),
		BlockBatch:   bindGameChange[SocialBatchInput](a, "social.blocks.add_batch"),
		Relations:    bindGameOperation[SocialRelationHookInput, SocialRelationPage](a, "social.relations.list"),
		Suggestions:  bindGameOperation[PageHookInput, FriendSuggestionPage](a, "social.friends.suggestions"),
		Request:      bindGameChange[SocialTargetHookInput](a, "social.friends.request"),
		Accept:       bindGameChange[SocialTargetHookInput](a, "social.friends.accept"),
		Cancel:       bindGameChange[SocialTargetHookInput](a, "social.friends.cancel_request"),
		Remove:       bindGameChange[SocialTargetHookInput](a, "social.friends.remove"),
		Block:        bindGameChange[SocialTargetHookInput](a, "social.blocks.add"),
		Unblock:      bindGameChange[SocialTargetHookInput](a, "social.blocks.remove"),
		Metadata:     bindGameChange[FriendMetadataHookInput](a, "social.friends.metadata"),
	}, allowBlocking); err != nil {
		return err
	}
	return relationshiphttp.RegisterCharacterProfiles(a.protectFriends, a.store.FriendCharacters,
		bindGameOperation[SocialTargetHookInput, []PublicCharacter](a, "social.friends.characters"))
}
