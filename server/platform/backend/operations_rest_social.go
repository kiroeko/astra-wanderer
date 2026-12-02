package backend

import (
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	chathttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/chat"
	relationshiphttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

type PageHookInput = httpapi.PageInput

type SocialRelationHookInput = relationshiphttp.SocialRelationHookInput
type SocialTargetHookInput = relationshiphttp.SocialTargetHookInput
type SocialSearchHookInput = relationshiphttp.SocialSearchHookInput
type FriendMetadataHookInput = relationshiphttp.FriendMetadataHookInput
type SocialBatchInput = relationshiphttp.SocialBatchInput

type NotificationPageHookInput struct {
	After  uint64 `json:"after"`
	Unread bool   `json:"unread"`
}

type NotificationIDsHookInput struct {
	IDs []uint64 `json:"ids"`
}

type NotificationHookInput struct {
	ID uint64 `json:"id"`
}

type ChatTargetHookInput = chathttp.ChatTargetHookInput
type ChatMessageHookInput = chathttp.ChatMessageHookInput
type ChatHistoryHookInput = chathttp.ChatHistoryHookInput

func socialRESTOperations(allowBlocking bool) []Operation {
	operations := []Operation{
		restOperation[SocialBatchInput, []PublicAccount]("social.accounts.lookup"),
		restOperation[SocialSearchHookInput, []PublicAccount]("social.accounts.search"),
		restOperation[EmptyOperationInput, []PublicAccount]("social.friends.list"),
		restOperation[SocialTargetHookInput, []PublicCharacter]("social.friends.characters"),
		restOperation[EmptyOperationInput, []FriendRequest]("social.friends.requests"),
		restOperation[SocialBatchInput, EmptyOperationInput]("social.friends.request_batch"),
		restOperation[SocialBatchInput, EmptyOperationInput]("social.friends.remove_batch"),
		restOperation[SocialRelationHookInput, SocialRelationPage]("social.relations.list"),
		restOperation[PageHookInput, FriendSuggestionPage]("social.friends.suggestions"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.friends.request"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.friends.accept"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.friends.cancel_request"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.friends.remove"),
		restOperation[FriendMetadataHookInput, EmptyOperationInput]("social.friends.metadata"),
		restOperation[NotificationPageHookInput, []inbox.Notification]("notifications.list"),
		restOperation[NotificationHookInput, EmptyOperationInput]("notifications.read"),
		restOperation[NotificationIDsHookInput, EmptyOperationInput]("notifications.delete"),
		restOperation[ChatHistoryHookInput, ChatPage]("chat.history"),
		restOperation[ChatMessageHookInput, ChatMessage]("chat.send"),
		restOperation[ChatMessageHookInput, ChatMessage]("chat.edit"),
		restOperation[ChatTargetHookInput, EmptyOperationInput]("chat.remove"),
	}
	if allowBlocking {
		operations = append(operations,
			restOperation[EmptyOperationInput, []PublicAccount]("social.blocks.list"),
			restOperation[SocialBatchInput, EmptyOperationInput]("social.blocks.add_batch"),
			restOperation[SocialTargetHookInput, EmptyOperationInput]("social.blocks.add"),
			restOperation[SocialTargetHookInput, EmptyOperationInput]("social.blocks.remove"))
	}
	return operations
}
