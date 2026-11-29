package backend

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

func (a *API) registerSocialRoutes() {
	a.registerSocialDirectoryRoutes()
	a.registerSocialBatchRoutes()
	a.Protect("GET /v1/social/accounts", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		input := SocialSearchHookInput{r.URL.Query().Get("name")}
		accounts, err := runGameREST(a, r, user, "social.accounts.search", input,
			func(ctx context.Context, projected SocialSearchHookInput) ([]PublicAccount, error) {
				return a.store.SearchAccounts(ctx, user.ID, projected.Name)
			})
		return Respond(w, accounts, err)
	})
	a.Protect("GET /v1/social/friends", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		friends, err := runGameREST(a, r, user, "social.friends.list", EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) ([]PublicAccount, error) {
				return a.store.Friends(ctx, user.ID)
			})
		return Respond(w, friends, err)
	})
	a.Protect("GET /v1/social/friends/{account}/characters", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		target := SocialTargetHookInput{r.PathValue("account")}
		list, err := runGameREST(a, r, user, "social.friends.characters", target,
			func(ctx context.Context, projected SocialTargetHookInput) ([]PublicCharacter, error) {
				if projected != target {
					return nil, ErrInvalid
				}
				return a.store.FriendCharacters(ctx, user.ID, target.AccountID)
			})
		return Respond(w, list, err)
	})
	a.Protect("GET /v1/social/friend-requests", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		requests, err := runGameREST(a, r, user, "social.friends.requests", EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) ([]FriendRequest, error) {
				return a.store.FriendRequests(ctx, user.ID)
			})
		return Respond(w, requests, err)
	})
	a.Protect("POST /v1/social/friends/{account}/request", a.socialTargetREST("social.friends.request", a.store.RequestFriend))
	a.Protect("POST /v1/social/friends/{account}/accept", a.socialTargetREST("social.friends.accept", a.store.AcceptFriend))
	a.Protect("PUT /v1/social/friends/{account}/metadata", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Metadata json.RawMessage `json:"metadata"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		original := FriendMetadataHookInput{SocialTargetHookInput: SocialTargetHookInput{r.PathValue("account")}, Metadata: input.Metadata}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "social.friends.metadata", original,
			func(ctx context.Context, projected FriendMetadataHookInput) error {
				if projected.AccountID != original.AccountID {
					return ErrInvalid
				}
				return a.store.SetFriendMetadata(ctx, user.ID, original.AccountID, projected.Metadata)
			}))
	})
	a.Protect("DELETE /v1/social/friends/{account}/request", a.socialTargetREST("social.friends.cancel_request",
		func(ctx context.Context, actor, target string) error {
			return a.store.RemoveFriend(ctx, actor, target, true)
		}))
	a.Protect("DELETE /v1/social/friends/{account}", a.socialTargetREST("social.friends.remove",
		func(ctx context.Context, actor, target string) error {
			return a.store.RemoveFriend(ctx, actor, target, false)
		}))
	a.Protect("GET /v1/social/blocks", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		blocks, err := runGameREST(a, r, user, "social.blocks.list", EmptyOperationInput{},
			func(ctx context.Context, _ EmptyOperationInput) ([]PublicAccount, error) {
				return a.store.Blocks(ctx, user.ID)
			})
		return Respond(w, blocks, err)
	})
	a.Protect("POST /v1/social/blocks/{account}", a.socialTargetREST("social.blocks.add", a.store.BlockAccount))
	a.Protect("DELETE /v1/social/blocks/{account}", a.socialTargetREST("social.blocks.remove", a.store.UnblockAccount))
	a.Protect("GET /v1/social/notifications", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		after, err := cursor(r)
		if err != nil {
			return err
		}
		input := NotificationPageHookInput{After: after, Unread: r.URL.Query().Get("unread") == "true"}
		list, err := runGameREST(a, r, user, "notifications.list", input,
			func(ctx context.Context, projected NotificationPageHookInput) ([]inbox.Notification, error) {
				return a.store.Inbox.List(ctx, user.ID, projected.After, projected.Unread)
			})
		return Respond(w, list, err)
	})
	a.Protect("POST /v1/social/notifications/{id}/read", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
		if err != nil || id == 0 {
			return ErrInvalid
		}
		target := NotificationHookInput{id}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "notifications.read", target,
			func(ctx context.Context, projected NotificationHookInput) error {
				if projected != target {
					return ErrInvalid
				}
				return a.store.Inbox.MarkRead(ctx, user.ID, id)
			}))
	})
	a.Protect("DELETE /v1/social/notifications", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var body NotificationIDsHookInput
		if err := ReadJSON(w, r, &body); err != nil {
			return err
		}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "notifications.delete", body,
			func(ctx context.Context, projected NotificationIDsHookInput) error {
				return a.store.Inbox.Delete(ctx, user.ID, projected.IDs)
			}))
	})
	a.Protect("GET /v1/chat/{scope}/{channel}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if r.PathValue("scope") == "room" {
			if forwarded, err := a.RouteRoom(w, r, r.PathValue("channel")); forwarded || err != nil {
				return err
			}
		}
		channel, err := a.resolveChat(r, user)
		if err != nil {
			return err
		}
		query := r.URL.Query()
		limit := defaultChatPageSize
		if text := query.Get("limit"); text != "" {
			limit, err = strconv.Atoi(text)
			if err != nil {
				return ErrInvalid
			}
		}
		target := ChatTargetHookInput{Scope: channel.scope, Channel: r.PathValue("channel")}
		input := ChatHistoryHookInput{ChatTargetHookInput: target, Before: query.Get("before"), After: query.Get("after"), Limit: limit}
		page, err := runGameREST(a, r, user, "chat.history", input, func(ctx context.Context, projected ChatHistoryHookInput) (ChatPage, error) {
			if projected.ChatTargetHookInput != target {
				return ChatPage{}, ErrInvalid
			}
			return a.store.chatHistory(ctx, user.ID, channel, projected.Before, projected.After, projected.Limit)
		})
		return Respond(w, page, err)
	})
	a.Protect("POST /v1/chat/{scope}/{channel}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if r.PathValue("scope") == "room" {
			if forwarded, err := a.RouteRoom(w, r, r.PathValue("channel")); forwarded || err != nil {
				return err
			}
		}
		channel, err := a.resolveChat(r, user)
		if err != nil {
			return err
		}
		var message struct {
			Body string `json:"body"`
		}
		if err := ReadJSON(w, r, &message); err != nil {
			return err
		}
		target := ChatTargetHookInput{Scope: channel.scope, Channel: r.PathValue("channel")}
		posted, err := runGameREST(a, r, user, "chat.send", ChatMessageHookInput{target, message.Body},
			func(ctx context.Context, projected ChatMessageHookInput) (ChatMessage, error) {
				if projected.ChatTargetHookInput != target {
					return ChatMessage{}, ErrInvalid
				}
				return a.store.sendChat(ctx, user, channel, r.Header.Get("Idempotency-Key"), projected.Body)
			})
		return Respond(w, posted, err)
	})
	a.Protect("PATCH /v1/chat/{scope}/{channel}/{message}", a.changeChat(true))
	a.Protect("DELETE /v1/chat/{scope}/{channel}/{message}", a.changeChat(false))
}

func (a *API) changeChat(edit bool) accountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if r.PathValue("scope") == "room" {
			if forwarded, err := a.RouteRoom(w, r, r.PathValue("channel")); forwarded || err != nil {
				return err
			}
		}
		channel, err := a.resolveChat(r, user)
		if err != nil {
			return err
		}
		id, err := strconv.ParseUint(r.PathValue("message"), 10, 64)
		if err != nil || id == 0 {
			return ErrInvalid
		}
		target := ChatTargetHookInput{Scope: channel.scope, Channel: r.PathValue("channel"), MessageID: id}
		if !edit {
			return emptyResponse(w, runGameRESTEmpty(a, r, user, "chat.remove", target,
				func(ctx context.Context, projected ChatTargetHookInput) error {
					if projected != target {
						return ErrInvalid
					}
					_, err := a.store.changeOwnChat(ctx, user.ID, channel, id, nil)
					return err
				}))
		}
		var body struct {
			Body string `json:"body"`
		}
		if err := ReadJSON(w, r, &body); err != nil {
			return err
		}
		message, err := runGameREST(a, r, user, "chat.edit", ChatMessageHookInput{target, body.Body},
			func(ctx context.Context, projected ChatMessageHookInput) (ChatMessage, error) {
				if projected.ChatTargetHookInput != target {
					return ChatMessage{}, ErrInvalid
				}
				return a.store.changeOwnChat(ctx, user.ID, channel, id, &projected.Body)
			})
		return Respond(w, message, err)
	}
}

func parseChatChannel(scope, key, account string) (chatChannel, error) {
	channel := chatChannel{scope: scope, key: key}
	if !ValidKey(channel.key, 64) {
		return chatChannel{}, ErrInvalid
	}
	switch channel.scope {
	case "direct":
		if channel.key == account {
			return chatChannel{}, ErrInvalid
		}
		channel.peer = channel.key
		channel.key = orderedPair(account, channel.peer).directChatKey()
	case "world":
		if channel.key != "global" {
			return chatChannel{}, ErrInvalid
		}
	case "party", "room", "guild":
	default:
		return chatChannel{}, ErrInvalid
	}
	return channel, nil
}

func (a *API) resolveChat(r *http.Request, user Identity) (chatChannel, error) {
	channel, err := parseChatChannel(r.PathValue("scope"), r.PathValue("channel"), user.ID)
	if err != nil {
		return chatChannel{}, err
	}
	switch channel.scope {
	case "party":
		party, err := a.store.PartyFor(r.Context(), user.ID)
		if err != nil {
			return chatChannel{}, err
		}
		if party == nil || party.ID != channel.key {
			return chatChannel{}, ErrForbidden
		}
	case "room":
		character := r.URL.Query().Get("character_id")
		if err := a.store.ownsCharacter(r.Context(), user.ID, character); err != nil {
			return chatChannel{}, err
		}
		if a.rooms.directory != nil {
			view, err := a.rooms.lookup(r.Context(), channel.key)
			if err != nil {
				return chatChannel{}, err
			}
			if view.Node.ID != a.rooms.node.ID {
				_, err := hostCall[struct{}](r.Context(), a.rooms.directory, view.Node, http.MethodGet,
					"/internal/v1/rooms/"+channel.key+"/connected/"+character, nil)
				return channel, err
			}
		}
		if !a.rooms.connectedTo(channel.key, character) {
			return chatChannel{}, ErrForbidden
		}
	case "guild":
		if _, err := guilds.Role(r.Context(), a.store.db, channel.key, user.ID); err != nil {
			return chatChannel{}, err
		}
	}
	return channel, nil
}

func (r *Rooms) connectedTo(roomID, character string) bool {
	room, found := r.localRoom(roomID)
	return found && slices.ContainsFunc(room.Members(), func(member netcode.RoomMember) bool {
		return member.Principal == character && member.State == netcode.MemberConnected
	})
}

func cursor(r *http.Request) (uint64, error) {
	text := r.URL.Query().Get("after")
	if text == "" {
		return 0, nil
	}
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return 0, ErrInvalid
	}
	return value, nil
}

func Respond(w http.ResponseWriter, body any, err error) error {
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, body)
	return nil
}

func emptyResponse(w http.ResponseWriter, err error) error {
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
