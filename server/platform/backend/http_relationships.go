package backend

import relationshiphttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/relationships"

func (a *API) registerSocialRoutes(allowBlocking bool) error {
	if err := relationshiphttp.RegisterPlayer(a.Protect, a.store.Social, relationshiphttp.PlayerOperations{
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
	return relationshiphttp.RegisterCharacterProfiles(a.Protect, a.store.FriendCharacters,
		bindGameOperation[SocialTargetHookInput, []PublicCharacter](a, "social.friends.characters"))
}
