package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
)

type chatChannel struct {
	scope string
	key   string
	peer  string
}

type ChatMessage = chat.Message
type ChatPage = chat.Page

const defaultChatPageSize = chat.DefaultPageSize

func (channel chatChannel) destination() chat.Channel {
	return chat.Channel{Scope: channel.scope, Key: channel.key, Peer: channel.peer}
}

func fromChatChannel(channel chat.Channel) chatChannel {
	return chatChannel{scope: channel.Scope, key: channel.Key, peer: channel.Peer}
}

func (s *Store) sendChat(ctx context.Context, user Identity, channel chatChannel, requestID, text string) (ChatMessage, error) {
	return s.Chat.Send(ctx, user.ID, channel.destination(), requestID, text)
}

func (s *Store) changeOwnChat(ctx context.Context, account string, channel chatChannel, id uint64, edit *string) (ChatMessage, error) {
	return s.Chat.ChangeOwn(ctx, account, channel.destination(), id, edit)
}

func (s *Store) chatHistory(ctx context.Context, account string, channel chatChannel, before, after string, limit int) (ChatPage, error) {
	return s.Chat.History(ctx, account, channel.destination(), before, after, limit)
}

func chatCursor(channel chatChannel, id uint64) string { return chat.Cursor(channel.destination(), id) }
