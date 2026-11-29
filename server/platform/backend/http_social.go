package backend

import (
	"context"
	"net/http"
	"slices"
	"strconv"

	chatapp "github.com/kiroeko/astra-wanderer/server/platform/application/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	chathttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func (a *API) registerChatRoutes() error {
	moderation, err := chatapp.NewModeration(a.store.db)
	if err != nil {
		return err
	}
	if err := chathttp.RegisterPlayer(a.Protect, a.store.Chat, a.chatAccess(), chathttp.PlayerOperations{
		History: bindGameOperation[ChatHistoryHookInput, ChatPage](a, "chat.history"),
		Send:    bindGameOperation[ChatMessageHookInput, ChatMessage](a, "chat.send"),
		Edit:    bindGameOperation[ChatMessageHookInput, ChatMessage](a, "chat.edit"),
		Remove:  bindGameChange[ChatTargetHookInput](a, "chat.remove"),
	}); err != nil {
		return err
	}
	return chathttp.RegisterOperator(a.operator, moderation)
}

type operatorChatPage = chatapp.OperatorPage
type operatorChatRemovalInput = chatapp.RemovalInput
type operatorChatRemovalReceipt = chatapp.RemovalReceipt

func parseChatChannel(scope, key, account string) (chatChannel, error) {
	channel, err := chat.PlayerChannel(scope, key, account)
	return fromChatChannel(channel), err
}

func (a *API) resolveChat(r *http.Request, user Identity) (chatChannel, error) {
	channel, err := a.chatAccess().Resolve(r, user)
	return fromChatChannel(channel), err
}

func (a *API) chatAccess() chathttp.ChannelAccess {
	return chathttp.ChannelAccess{
		Party: func(ctx context.Context, account, channel string) error {
			party, err := a.store.PartyFor(ctx, account)
			if err == nil && (party == nil || party.ID != channel) {
				return ErrForbidden
			}
			return err
		},
		Guild: func(ctx context.Context, account, channel string) error {
			_, err := guilds.Role(ctx, a.store.db, channel, account)
			return err
		},
		Room:        a.authorizeRoomChat,
		ForwardRoom: a.RouteRoom,
	}
}

func (a *API) authorizeRoomChat(r *http.Request, user Identity, channel string) error {
	character := r.URL.Query().Get("character_id")
	if err := a.store.ownsCharacter(r.Context(), user.ID, character); err != nil {
		return err
	}
	if a.rooms.directory != nil {
		view, err := a.rooms.lookup(r.Context(), channel)
		if err != nil {
			return err
		}
		if view.Node.ID != a.rooms.node.ID {
			_, err := hostCall[struct{}](r.Context(), a.rooms.directory, view.Node, http.MethodGet,
				"/internal/v1/rooms/"+channel+"/connected/"+character, nil)
			return err
		}
	}
	if !a.rooms.connectedTo(channel, character) {
		return ErrForbidden
	}
	return nil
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
