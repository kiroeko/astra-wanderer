package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestMySQLFriendChatAndNotificationVisibility(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	newUser := func(name string) Identity {
		t.Helper()
		email, password := strings.ToLower(rand.Text())+"@example.test", rand.Text()
		if _, err := store.CreateAccount(ctx, email, name, password, Player); err != nil {
			t.Fatal(err)
		}
		user, err := store.Login(ctx, email, password)
		if err != nil {
			t.Fatal(err)
		}
		return user.Identity
	}
	a, b, c := newUser("灯塔"), newUser("船坞"), newUser("过客")
	pair := orderedPair(a.ID, b.ID)
	chat := chatChannel{scope: "direct", key: pair.first + "/" + pair.second, peer: b.ID}
	if _, err := store.sendChat(ctx, a, chat, rand.Text(), "你好"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unapproved direct chat: %v", err)
	}
	for range 2 {
		if err := store.RequestFriend(ctx, a.ID, b.ID); err != nil {
			t.Fatal(err)
		}
	}
	notices, err := store.Notifications(ctx, b.ID, 0, true)
	if err != nil || len(notices) != 1 || notices[0].Kind != "friend_request" {
		t.Fatalf("idempotent invitation receipt: %+v, %v", notices, err)
	}
	if err := store.ReadNotification(ctx, c.ID, notices[0].ID); err != nil {
		t.Fatal(err)
	}
	stillUnread, err := store.Notifications(ctx, b.ID, 0, true)
	if err != nil || len(stillUnread) != 1 {
		t.Fatalf("another user marked the notification read: %v", err)
	}
	if err := store.ReadNotification(ctx, b.ID, notices[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptFriend(ctx, a.ID, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("sender was able to accept its own request: %v", err)
	}
	if err := store.AcceptFriend(ctx, b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, b); err != nil {
		t.Fatal(err)
	}
	friends, err := store.Friends(ctx, a.ID)
	if err != nil || len(friends) != 1 || friends[0].ID != b.ID || !friends[0].Online {
		t.Fatalf("friend lookup lost buddy or presence: %+v (%v)", friends, err)
	}
	key := rand.Text()
	first, err := store.sendChat(ctx, a, chat, key, "晚上好")
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := store.sendChat(ctx, a, chat, key, "晚上好")
	if err != nil || duplicate.ID != first.ID {
		t.Fatalf("duplicate message changed id: %v", err)
	}
	chat.peer = a.ID
	page, err := store.chatHistory(ctx, b.ID, chat, "", "", defaultChatPageSize)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Body != "晚上好" {
		t.Fatalf("missing received chat: %+v (%v)", page, err)
	}
	text := "晚上好，一起探索"
	if _, err := store.changeOwnChat(ctx, b.ID, chat, first.ID, &text); !errors.Is(err, ErrNotFound) {
		t.Fatalf("recipient edited another player's message: %v", err)
	}
	authorChannel := chat
	authorChannel.peer = b.ID
	edited, err := store.changeOwnChat(ctx, a.ID, authorChannel, first.ID, &text)
	if err != nil || edited.ID != first.ID || edited.EditedAt == nil || edited.Body != text {
		t.Fatalf("author edit = %+v, %v", edited, err)
	}
	duplicate, err = store.sendChat(ctx, a, authorChannel, key, "晚上好")
	if err != nil || duplicate.ID != first.ID || duplicate.Body != text {
		t.Fatalf("a send retry lost the existing edit: %+v, %v", duplicate, err)
	}
	if _, err := store.changeOwnChat(ctx, a.ID, authorChannel, first.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.sendChat(ctx, a, authorChannel, key, "晚上好"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a send retry restored a removed message: %v", err)
	}
	if err := store.BlockAccount(ctx, b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.chatHistory(ctx, b.ID, chat, "", page.Newer, defaultChatPageSize); !errors.Is(err, ErrForbidden) {
		t.Fatalf("block did not stop chat: %v", err)
	}
	search, err := store.SearchAccounts(ctx, a.ID, b.DisplayName)
	if err != nil || len(search) != 0 {
		t.Fatalf("blocked account remains searchable: %+v (%v)", search, err)
	}
}
