package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresFriendChatAndNotificationVisibility(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	newUser := func(name string) Identity {
		t.Helper()
		username, password := strings.ToLower(rand.Text()), rand.Text()
		if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: name, Password: password}, Player); err != nil {
			t.Fatal(err)
		}
		user, err := store.Login(ctx, username, password)
		if err != nil {
			t.Fatal(err)
		}
		return user.Identity
	}
	suffix := rand.Text()[:8]
	a, b, c := newUser("Harbor"), newUser("DockÄö%_"+suffix), newUser("DockÄöAb"+suffix)
	search, err := store.SearchAccounts(ctx, a.ID, "dockäÖ%_"+suffix)
	if err != nil || len(search) != 1 || search[0].ID != b.ID {
		t.Fatalf("case-insensitive literal search: %+v, %v", search, err)
	}
	pair := orderedPair(a.ID, b.ID)
	chat := chatChannel{scope: "direct", key: pair.first + "/" + pair.second, peer: b.ID}
	if _, err := store.sendChat(ctx, a, chat, rand.Text(), "你好"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unapproved direct chat: %v", err)
	}
	if err := store.RequestFriend(ctx, a.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestFriend(ctx, a.ID, b.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate pending request = %v, want conflict", err)
	}
	notices, err := store.Inbox.List(ctx, b.ID, 0, true)
	if err != nil || len(notices) != 1 || notices[0].Kind != "friend_request" {
		t.Fatalf("idempotent invitation receipt: %+v, %v", notices, err)
	}
	if err := store.Inbox.MarkRead(ctx, c.ID, notices[0].ID); err != nil {
		t.Fatal(err)
	}
	stillUnread, err := store.Inbox.List(ctx, b.ID, 0, true)
	if err != nil || len(stillUnread) != 1 {
		t.Fatalf("another user marked the notification read: %v", err)
	}
	if err := store.Inbox.MarkRead(ctx, b.ID, notices[0].ID); err != nil {
		t.Fatal(err)
	}
	requests, err := store.FriendRequests(ctx, b.ID)
	if err != nil || len(requests) != 1 || requests[0].From != a.ID || requests[0].Name != a.DisplayName {
		t.Fatalf("friend request sender: %+v, %v", requests, err)
	}
	if err := store.AcceptFriend(ctx, a.ID, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("sender was able to accept its own request: %v", err)
	}
	if err := store.AcceptFriend(ctx, b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, b.ID, rand.Text(), "fixture", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	chars, err := store.FriendCharacters(ctx, a.ID, b.ID)
	if err != nil || len(chars) != 1 || chars[0].ID != character.ID {
		t.Fatalf("public friend characters: %+v, %v", chars, err)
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
	blocks, err := store.Blocks(ctx, b.ID)
	if err != nil || len(blocks) != 1 || blocks[0].ID != a.ID {
		t.Fatalf("blocked account list: %+v, %v", blocks, err)
	}
	if _, err := store.chatHistory(ctx, b.ID, chat, "", page.Newer, defaultChatPageSize); !errors.Is(err, ErrForbidden) {
		t.Fatalf("block did not stop chat: %v", err)
	}
	search, err = store.SearchAccounts(ctx, a.ID, b.DisplayName)
	if err != nil || len(search) != 0 {
		t.Fatalf("blocked account remains searchable: %+v (%v)", search, err)
	}
}

func TestPostgresFriendRemovalWakesOnlyItsDirectChat(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	first := roomTestSession(t, ctx, store, Player, "game")
	second := roomTestSession(t, ctx, store, Player, "game")
	third := roomTestSession(t, ctx, store, Player, "game")
	if err := store.RequestFriend(ctx, first.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptFriend(ctx, second.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestFriend(ctx, first.ID, third.ID); err != nil {
		t.Fatal(err)
	}
	pair, unrelated := orderedPair(first.ID, second.ID), orderedPair(first.ID, third.ID)
	channel := "chat:direct:" + pair.first + "/" + pair.second
	other := "chat:direct:" + unrelated.first + "/" + unrelated.second
	expectRevision := func(want uint64) {
		t.Helper()
		versions := make(map[string]uint64)
		if err := store.readLiveVersions(ctx, []string{channel, other}, versions); err != nil {
			t.Fatal(err)
		}
		if versions[channel] != want || versions[other] != 0 {
			t.Fatalf("direct chat revisions = %v, want %d for the affected pair and zero for the unrelated pair", versions, want)
		}
	}
	if err := store.RemoveFriend(ctx, first.ID, third.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := store.RemoveFriend(ctx, first.ID, second.ID, true); err != nil {
		t.Fatal(err)
	}
	expectRevision(0)
	if requests, err := store.FriendRequests(ctx, third.ID); err != nil || len(requests) != 0 {
		t.Fatalf("pending-only removal left a request: %+v, %v", requests, err)
	}
	if err := store.RemoveFriend(ctx, second.ID, first.ID, false); err != nil {
		t.Fatal(err)
	}
	expectRevision(1)
	if err := store.RemoveFriend(ctx, first.ID, second.ID, false); err != nil {
		t.Fatal(err)
	}
	expectRevision(1)
}

func TestPostgresGuildInvitesAndChatCursors(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	owner := roomTestSession(t, ctx, store, Player, "game")
	member := roomTestSession(t, ctx, store, Player, "game")
	guild, err := store.Guilds.Create(ctx, owner.ID, "Fleet"+rand.Text()[:10], false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Guilds.Create(ctx, member.ID, strings.ToLower(guild.Name), false); !errors.Is(err, guilds.ErrConflict) {
		t.Fatalf("duplicate case-insensitive name: %v", err)
	}
	directory, err := store.Guilds.Directory(ctx, guilds.DirectoryFilter{Search: guild.Name, MinSize: 1, MaxSize: 64}, "", 32)
	if err != nil || !slices.ContainsFunc(directory.Guilds, func(item guilds.Guild) bool { return item.ID == guild.ID }) {
		t.Fatalf("guild directory: %+v, %v", directory, err)
	}
	if _, err := store.Guilds.Join(ctx, guild.ID, member.ID); !errors.Is(err, guilds.ErrForbidden) {
		t.Fatalf("private guild admitted an uninvited member: %v", err)
	}
	for range 2 {
		if err := store.Guilds.Invite(ctx, guild.ID, owner.ID, member.ID); err != nil {
			t.Fatal(err)
		}
	}
	notices, err := store.Inbox.List(ctx, member.ID, 0, true)
	if err != nil || len(notices) != 1 || notices[0].Kind != "guild_invite" {
		t.Fatalf("duplicate invite delivery: %+v, %v", notices, err)
	}
	for range 2 {
		joined, err := store.Guilds.Join(ctx, guild.ID, member.ID)
		if err != nil || joined.Size != 2 {
			t.Fatalf("join or retry: %+v, %v", joined, err)
		}
	}
	if err := store.Guilds.EditMember(ctx, guild.ID, owner.ID, member.ID, "officer"); err != nil {
		t.Fatal(err)
	}
	current, err := store.Guilds.Current(ctx, member.ID)
	if err != nil || current == nil || !slices.ContainsFunc(current.Members, func(m guilds.Member) bool {
		return m.Account == member.ID && m.Role == "officer"
	}) {
		t.Fatalf("updated member: %+v, %v", current, err)
	}
	channel := chatChannel{scope: "guild", key: guild.ID}
	var ids []uint64
	for _, body := range []string{"one", "two", "three"} {
		message, err := store.sendChat(ctx, owner.Identity, channel, rand.Text(), body)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, message.ID)
	}
	readPage := func(before, after string, want ...uint64) ChatPage {
		t.Helper()
		page, err := store.chatHistory(ctx, member.ID, channel, before, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		var got []uint64
		for _, message := range page.Messages {
			got = append(got, message.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("chat page: %v, want %v", got, want)
		}
		return page
	}
	latest := readPage(chatCursor(channel, math.MaxUint64), "", ids[1], ids[2])
	oldest := readPage(latest.Older, "", ids[0])
	readPage("", oldest.Newer, ids[1], ids[2])
	readPage("", chatCursor(channel, math.MaxUint64))
	if _, err := store.changeOwnChat(ctx, owner.ID, channel, math.MaxUint64, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown uint64 message: %v", err)
	}
	if err := store.Guilds.EditMember(ctx, guild.ID, owner.ID, member.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.chatHistory(ctx, member.ID, channel, "", latest.Newer, 2); !errors.Is(err, ErrForbidden) {
		t.Fatalf("removed member read chat: %v", err)
	}
}

func TestPostgresAccountNotesAuditAndReplay(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	actor := roomTestSession(t, ctx, store, Operator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	key := rand.Text()
	if _, err := store.addAccountNote(ctx, player.Identity, player.ID, key, "test"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("player created an operator note: %v", err)
	}
	const body = "note with a quote \" and newline\nsecond line"
	first, err := store.addAccountNote(ctx, actor.Identity, player.ID, key, body)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := store.addAccountNote(ctx, actor.Identity, player.ID, key, body)
	if err != nil || first != retry {
		t.Fatalf("same note retry: %+v, %v", retry, err)
	}
	if _, err := store.addAccountNote(ctx, actor.Identity, player.ID, key, "changed"); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting note replay: %v", err)
	}
	second, err := store.addAccountNote(ctx, actor.Identity, player.ID, rand.Text(), "later")
	if err != nil {
		t.Fatal(err)
	}
	notes, err := store.accountNotes(ctx, player.ID, math.MaxUint64)
	if err != nil || !slices.Equal(notes, []AccountNote{second, first}) {
		t.Fatalf("note order: %+v, %v", notes, err)
	}
	notes, err = store.accountNotes(ctx, player.ID, second.ID)
	if err != nil || !slices.Equal(notes, []AccountNote{first}) {
		t.Fatalf("note cursor: %+v, %v", notes, err)
	}
	for _, id := range []uint64{first.ID, first.ID, math.MaxUint64} {
		if err := store.deleteAccountNote(ctx, actor.Identity, player.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.addAccountNote(ctx, actor.Identity, player.ID, key, body); !errors.Is(err, ErrConflict) {
		t.Fatalf("deleted note resurrected: %v", err)
	}
	audit, err := store.auditHistory(ctx, auditFilter{Actor: actor.ID, Target: player.ID, Limit: 10})
	if err != nil || len(audit) != 3 || audit[0].Action != "remove_account_note" {
		t.Fatalf("one audit per committed change: %+v, %v", audit, err)
	}
	var payload struct {
		Note uint64 `json:"note_id"`
	}
	if err := json.Unmarshal(audit[0].Details, &payload); err != nil || payload.Note != first.ID {
		t.Fatalf("audit JSONB: %s, %v", audit[0].Details, err)
	}
}

func TestPostgresDashboardCountsDistinctLivePlayers(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, _, entry := roomTestHosts(t, ctx, store)
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	first, second := presenceTestSessions(t, ctx, store)
	dashboard := func() Dashboard {
		t.Helper()
		var view Dashboard
		roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/admin/dashboard", operator.AccessToken, "", http.StatusOK, &view)
		return view
	}
	original := dashboard()
	for _, session := range []Session{first, second} {
		roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/presence", session.AccessToken, "", http.StatusNoContent, nil)
	}
	if view := dashboard(); view.Online != original.Online+1 {
		t.Fatalf("two live sessions of one account: original=%d now=%d", original.Online, view.Online)
	}
	if err := store.Logout(ctx, first.Identity); err != nil {
		t.Fatal(err)
	}
	if view := dashboard(); view.Online != original.Online+1 {
		t.Fatalf("logout hid the other live session: %+v", view)
	}
	if err := store.Logout(ctx, second.Identity); err != nil {
		t.Fatal(err)
	}
	if view := dashboard(); view.Online != original.Online {
		t.Fatalf("revoked sessions still counted: %+v", view)
	}
}
