package backend

import (
	"crypto/rand"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresOperatorChatHistory(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	newLogin := func(role Role) Session {
		t.Helper()
		username, password := rand.Text(), rand.Text()
		if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Chat fixture", Password: password}, role); err != nil {
			t.Fatal(err)
		}
		var session Session
		var err error
		if role == Player {
			session, err = store.Login(ctx, username, password)
		} else {
			session, err = store.login(ctx, username, password, "operator")
		}
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	a, b := newLogin(Player), newLogin(Player)
	moderator, operator, admin := newLogin(Moderator), newLogin(Operator), newLogin(Admin)
	room := chatChannel{scope: "room", key: rand.Text()}
	otherRoom := chatChannel{scope: "room", key: rand.Text()}
	send := func(host *Store, author Session, channel chatChannel, body string) ChatMessage {
		t.Helper()
		message, err := host.sendChat(ctx, author.Identity, channel, rand.Text(), body)
		if err != nil {
			t.Fatal(err)
		}
		return message
	}
	m1 := send(store, a, room, "Oldest")
	send(store, a, otherRoom, "Another room")
	m2 := send(peer, b, room, "Second")
	m3 := send(store, a, room, "Third")
	send(peer, b, chatChannel{scope: "world", key: "global"}, "World message")
	m4 := send(peer, b, room, "Fourth")
	m5 := send(store, a, room, "Latest")
	if err := store.RequestFriend(ctx, a.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := peer.AcceptFriend(ctx, b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	pair := orderedPair(a.ID, b.ID)
	direct := chatChannel{scope: "direct", key: pair.first + "/" + pair.second, peer: b.ID}
	private := send(store, a, direct, "Private conversation")
	if err := store.BlockAccount(ctx, b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	edit := "Edited latest"
	if _, err := store.changeOwnChat(ctx, a.ID, room, m5.ID, &edit); err != nil {
		t.Fatal(err)
	}
	get := func(host *httptest.Server, session Session, query url.Values, status int) operatorChatPage {
		t.Helper()
		var page operatorChatPage
		var output any
		if status == 200 {
			output = &page
		}
		roomTestRequest(t, ctx, host, "GET", "/v1/admin/chat?"+query.Encode(), session.AccessToken, "", status, output)
		return page
	}
	assertRows := func(page operatorChatPage, older, newer bool, messages ...ChatMessage) {
		t.Helper()
		ids := make([]string, len(page.Messages))
		for i, shown := range page.Messages {
			ids[i] = shown.ID
		}
		want := make([]string, len(messages))
		for i, row := range messages {
			want[i] = strconv.FormatUint(row.ID, 10)
		}
		if page.Messages == nil || !slices.Equal(ids, want) || (page.Older != "") != older || (page.Newer != "") != newer {
			t.Fatalf("unexpected page, ids %v vs %v, older/newer %t/%t, expected %t/%t: %+v", ids, want,
				page.Older != "", page.Newer != "", older, newer, page)
		}
	}
	query := url.Values{"scope": {"room"}, "channel": {room.key}, "limit": {"2"}}
	latest := get(second, moderator, query, 200)
	assertRows(latest, true, false, m5, m4)
	if latest.Messages[0].Body != edit || latest.Messages[0].EditedAt == nil {
		t.Fatalf("a different host missed the edit projection: %+v", latest.Messages[0])
	}
	query.Set("before", latest.Older)
	middle := get(first, moderator, query, 200)
	assertRows(middle, true, true, m3, m2)
	query.Set("before", middle.Older)
	oldest := get(second, moderator, query, 200)
	assertRows(oldest, false, true, m1)
	query.Del("before")
	query.Set("after", oldest.Newer)
	middleAgain := get(second, moderator, query, 200)
	assertRows(middleAgain, true, true, m3, m2)
	query.Set("after", middleAgain.Newer)
	assertRows(get(first, moderator, query, 200), true, false, m5, m4)

	query.Del("after")
	query.Set("before", latest.Older)
	query.Set("channel", otherRoom.key)
	get(second, moderator, query, 400)
	query.Set("channel", room.key)
	query.Set("sender_id", a.ID)
	get(second, moderator, query, 400)
	query.Del("before")
	assertRows(get(first, moderator, query, 200), true, false, m5, m3)
	query.Del("sender_id")
	if _, err := peer.changeOwnChat(ctx, b.ID, room, m4.ID, nil); err != nil {
		t.Fatal(err)
	}
	query.Set("before", latest.Older)
	assertRows(get(second, moderator, query, 200), true, true, m3, m2)

	mixed := get(first, moderator, url.Values{"sender_id": {a.ID}}, 200)
	for _, message := range mixed.Messages {
		if message.Scope == "direct" || message.Sender != a.ID {
			t.Fatalf("mixed history exceeded its filter: %+v", message)
		}
	}
	if len(mixed.Messages) != 4 {
		t.Fatalf("wrong mixed message count: %+v", mixed)
	}
	get(first, moderator, url.Values{"scope": {"direct"}}, 400)
	privateQuery := url.Values{"scope": {"direct"}, "channel": {direct.key}, "limit": {"1"}}
	get(first, moderator, privateQuery, 403)
	get(second, a, privateQuery, 403)
	assertRows(get(second, admin, privateQuery, 200), false, false, private)
	assertRows(get(second, operator, privateQuery, 200), false, false, private)
	template, err := store.saveOperatorTemplate(ctx, admin.Identity, staff.Template{
		Key: rand.Text(), Name: "Chat without private access", Permissions: []string{"chat.read"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.assignOperatorTemplate(ctx, admin.Identity, operator.ID, "", template.Key); err != nil {
		t.Fatal(err)
	}
	get(second, operator, privateQuery, 403)
	get(second, operator, url.Values{"scope": {"world"}}, 200)
	privateQuery.Set("channel", pair.second+"/"+pair.first)
	get(second, admin, privateQuery, 400)
	privateQuery.Set("channel", direct.key)
	privateQuery.Set("before", latest.Older)
	get(second, admin, privateQuery, 400)
	query.Set("after", oldest.Newer)
	get(first, moderator, query, 400)
	get(first, admin, url.Values{"unknown": {"1"}}, 400)
	get(first, admin, url.Values{"limit": {"1", "2"}}, 400)
	get(first, admin, url.Values{"limit": {"101"}}, 400)
	get(first, admin, url.Values{"before": {strings.Repeat("a", 353)}}, 400)
	assertRows(get(first, admin, url.Values{"scope": {"guild"}, "channel": {rand.Text()}}, 200), false, false)
}
