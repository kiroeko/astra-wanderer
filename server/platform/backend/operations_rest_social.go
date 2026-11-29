package backend

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

type PageHookInput = httpapi.PageInput

type SocialRelationHookInput struct {
	PageHookInput
	State string `json:"state"`
}

type SocialTargetHookInput struct {
	AccountID string `json:"account_id"`
}

type SocialSearchHookInput struct {
	Name string `json:"name"`
}

type FriendMetadataHookInput struct {
	SocialTargetHookInput
	Metadata json.RawMessage `json:"metadata"`
}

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

type ChatTargetHookInput struct {
	Scope     string `json:"scope"`
	Channel   string `json:"channel"`
	MessageID uint64 `json:"message_id,omitempty"`
}

type ChatMessageHookInput struct {
	ChatTargetHookInput
	Body string `json:"body"`
}

type ChatHistoryHookInput struct {
	ChatTargetHookInput
	Before, After string
	Limit         int
}

func socialRESTOperations() []Operation {
	return []Operation{
		restOperation[SocialBatchInput, []PublicAccount]("social.accounts.lookup"),
		restOperation[SocialSearchHookInput, []PublicAccount]("social.accounts.search"),
		restOperation[EmptyOperationInput, []PublicAccount]("social.friends.list"),
		restOperation[SocialTargetHookInput, []PublicCharacter]("social.friends.characters"),
		restOperation[EmptyOperationInput, []FriendRequest]("social.friends.requests"),
		restOperation[EmptyOperationInput, []PublicAccount]("social.blocks.list"),
		restOperation[SocialBatchInput, EmptyOperationInput]("social.friends.request_batch"),
		restOperation[SocialBatchInput, EmptyOperationInput]("social.friends.remove_batch"),
		restOperation[SocialBatchInput, EmptyOperationInput]("social.blocks.add_batch"),
		restOperation[SocialRelationHookInput, SocialRelationPage]("social.relations.list"),
		restOperation[PageHookInput, FriendSuggestionPage]("social.friends.suggestions"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.friends.request"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.friends.accept"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.friends.cancel_request"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.friends.remove"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.blocks.add"),
		restOperation[SocialTargetHookInput, EmptyOperationInput]("social.blocks.remove"),
		restOperation[FriendMetadataHookInput, EmptyOperationInput]("social.friends.metadata"),
		restOperation[NotificationPageHookInput, []inbox.Notification]("notifications.list"),
		restOperation[NotificationHookInput, EmptyOperationInput]("notifications.read"),
		restOperation[NotificationIDsHookInput, EmptyOperationInput]("notifications.delete"),
		restOperation[ChatHistoryHookInput, ChatPage]("chat.history"),
		restOperation[ChatMessageHookInput, ChatMessage]("chat.send"),
		restOperation[ChatMessageHookInput, ChatMessage]("chat.edit"),
		restOperation[ChatTargetHookInput, EmptyOperationInput]("chat.remove"),
	}
}

func (a *API) socialTargetREST(operation string, execute func(context.Context, string, string) error) accountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, user Identity) error {
		input := SocialTargetHookInput{AccountID: r.PathValue("account")}
		err := runGameRESTEmpty(a, r, user, operation, input, func(ctx context.Context, projected SocialTargetHookInput) error {
			if projected != input {
				return ErrInvalid
			}
			return execute(ctx, user.ID, input.AccountID)
		})
		return emptyResponse(w, err)
	}
}
