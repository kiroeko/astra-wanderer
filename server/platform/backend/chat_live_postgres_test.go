package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresChatLiveOrderedModes(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 16*time.Second)
	defer stop()
	entry, worker := chatPresenceFixtureHosts(t, ctx, first, second)
	alice := roomTestSession(t, ctx, first, Player, "game")
	bob := roomTestSession(t, ctx, second, Player, "game")
	observer := roomTestSession(t, ctx, second, Player, "game")
	const channel = "/v1/chat/world/global"
	presence := channel + "/presence/live"
	var before ChatPage
	roomTestRequest(t, ctx, worker, http.MethodGet, channel, observer.AccessToken, "", http.StatusOK, &before)
	roomTestRequest(t, ctx, entry, http.MethodGet, presence+"?delivery=arbitrary", alice.AccessToken, "", http.StatusBadRequest, nil)
	ordinary, _ := openChatPresenceFixture(t, ctx, worker, presence, observer)
	defer ordinary.body.Close()

	aliceFeed, aliceID := openChatDelivery(t, ctx, entry, alice, channel, chatTemporary)
	bobFeed, bobID := openChatDelivery(t, ctx, worker, bob, channel, chatPersistent)
	request := rand.Text()
	// A channel listener may send through either host, using the authenticated login and exact subscription.
	send := func(host *httptest.Server, user Session, subscription, key, body string, status int) ChatLiveSendReceipt {
		return requestChatDelivery(t, ctx, host, user, channel, subscription, key, body, status)
	}
	send(entry, bob, aliceID, rand.Text(), "wrong owner", http.StatusForbidden)
	temporary := send(worker, alice, aliceID, request, "short greeting", http.StatusOK)
	if temporary.Persistent || temporary.MessageID != 0 || temporary.Sequence == 0 {
		t.Fatalf("invalid temporary receipt: %+v", temporary)
	}
	if replay := send(entry, alice, aliceID, request, "short greeting", http.StatusOK); replay != temporary {
		t.Fatalf("retry changed receipt: before %+v after %+v", temporary, replay)
	}
	send(entry, alice, aliceID, request, "changed greeting", http.StatusConflict)
	callChatJSON(t, ctx, entry, alice, http.MethodPost, channel, request, map[string]string{"body": "short greeting"}, http.StatusConflict, nil)
	short := nextChatDelivery(t, aliceFeed.reader)
	if short.Sequence != temporary.Sequence || short.Persistent || short.Message.ID != 0 || short.Message.Body != "short greeting" ||
		short.Message.Sender != alice.ID || short.Message.SenderName != alice.DisplayName || short.Message.Scope != "world" ||
		short.Message.Channel != "global" || short.Message.CreatedAt.IsZero() {
		t.Fatalf("typed temporary event: %+v", short)
	}
	if fromWorker := nextChatDelivery(t, bobFeed.reader); fromWorker != short {
		t.Fatalf("two hosts emitted different payloads: %+v, %+v", short, fromWorker)
	}
	durable := send(entry, bob, bobID, rand.Text(), "saved answer", http.StatusOK)
	saved := nextChatDelivery(t, bobFeed.reader)
	if !durable.Persistent || durable.MessageID == 0 || durable.Sequence != 0 || !saved.Persistent || saved.Message.ID != durable.MessageID ||
		saved.Message.Body != "saved answer" || saved.Sequence != short.Sequence+1 {
		t.Fatalf("persistent receipt %+v, typed event %+v", durable, saved)
	}
	if fromEntry := nextChatDelivery(t, aliceFeed.reader); fromEntry != saved {
		t.Fatalf("entry typed payload changed: %+v", fromEntry)
	}
	var legacy ChatMessage
	callChatJSON(t, ctx, entry, alice, http.MethodPost, channel, rand.Text(), map[string]string{"body": "traditional send"}, http.StatusOK, &legacy)
	if got := nextChatDelivery(t, bobFeed.reader); !got.Persistent || got.Message != legacy || got.Sequence != saved.Sequence+1 {
		t.Fatalf("legacy message missing from live channel: %+v", got)
	}
	var history ChatPage
	roomTestRequest(t, ctx, worker, http.MethodGet, channel+"?after="+before.Newer, observer.AccessToken, "", http.StatusOK, &history)
	if len(history.Messages) != 2 || history.Messages[0].ID != saved.Message.ID || history.Messages[1].ID != legacy.ID {
		t.Fatalf("player outside the live channel saw unexpected history: %+v", history)
	}
	roomTestRequest(t, ctx, entry, http.MethodPatch, channel+"/0", alice.AccessToken, "{\"body\":\"edit\"}", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, entry, http.MethodDelete, channel+"/0", alice.AccessToken, "", http.StatusBadRequest, nil)

	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/social/blocks/"+alice.ID, bob.AccessToken, "", http.StatusNoContent, nil)
	blocked := send(entry, alice, aliceID, rand.Text(), "discard for blocked recipient", http.StatusOK)
	marker := send(worker, bob, bobID, rand.Text(), "blocked channel barrier", http.StatusOK)
	if got := nextChatDelivery(t, bobFeed.reader); got.Message.ID != marker.MessageID || got.Sequence != blocked.Sequence+1 {
		t.Fatalf("blocked sender leaked or barrier moved out of order: %+v", got)
	}
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/social/blocks/"+alice.ID, bob.AccessToken, "", http.StatusNoContent, nil)
	replacement, replacementID := openChatDelivery(t, ctx, entry, bob, channel, chatTemporary)
	if replacementID == bobID {
		t.Fatal("same login reconnect reused its delivery subscription")
	}
	if event, _ := nextChatLiveEvent(t, bobFeed.reader); event != "revoked" {
		t.Fatalf("old subscription event=%s after takeover", event)
	}
	assertPresenceStreamClosed(t, bobFeed.reader)
	send(worker, bob, bobID, rand.Text(), "stale subscription", http.StatusForbidden)
	next := send(worker, alice, aliceID, rand.Text(), "join boundary", http.StatusOK)
	if got := nextChatDelivery(t, replacement.reader); got.Message.Body != "join boundary" || got.Sequence != next.Sequence {
		t.Fatalf("late subscriber replayed earlier payload: %+v", got)
	}
	roomTestRequest(t, ctx, worker, http.MethodDelete, "/v1/sessions/current", bob.AccessToken, "", http.StatusNoContent, nil)
	if event, _ := nextChatLiveEvent(t, replacement.reader); event != "revoked" {
		t.Fatalf("revoked login received event %s", event)
	}
	assertPresenceStreamClosed(t, replacement.reader)
	send(entry, bob, replacementID, rand.Text(), "revoked login", http.StatusUnauthorized)
}

func TestPostgresChatLiveMembershipAndBlocksAreRecheckedAtDelivery(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 16*time.Second)
	defer stop()
	entry, worker := operatorTestHost(t, first, nil), operatorTestHost(t, second, nil)
	// Paused dispatch lets a real authorization change commit before the pending frame is read.
	dispatch := func() {
		t.Helper()
		if err := worker.Config.Handler.(*API).pollLive(ctx); err != nil {
			t.Fatal(err)
		}
	}
	alice := roomTestSession(t, ctx, first, Player, "game")
	bob := roomTestSession(t, ctx, second, Player, "game")
	party, err := first.CreatePartyWithSettings(ctx, alice.ID, 3, PartySettings{JoinPolicy: PartyOpen})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/chat/party/" + party.ID
	join := "/v1/parties/" + party.ID + "/join"
	roomTestRequest(t, ctx, worker, http.MethodPost, join, bob.AccessToken, "", http.StatusOK, nil)
	_, sender := openChatDelivery(t, ctx, entry, alice, path, chatTemporary)
	receiving, _ := openChatDelivery(t, ctx, worker, bob, path, chatPersistent)
	requestChatDelivery(t, ctx, entry, alice, path, sender, rand.Text(), "committed before removal", http.StatusOK)
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/parties/"+party.ID+"/members/"+bob.ID, alice.AccessToken, "", http.StatusNoContent, nil)
	roomTestRequest(t, ctx, worker, http.MethodPost, join, bob.AccessToken, "", http.StatusOK, nil)
	dispatch()
	if event, _ := nextChatLiveEvent(t, receiving.reader); event != "revoked" {
		t.Fatalf("the previous membership read queued event %s after rejoining", event)
	}
	assertPresenceStreamClosed(t, receiving.reader)

	receiving, _ = openChatDelivery(t, ctx, worker, bob, path, chatPersistent)
	requestChatDelivery(t, ctx, entry, alice, path, sender, rand.Text(), "committed before block", http.StatusOK)
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/social/blocks/"+alice.ID, bob.AccessToken, "", http.StatusNoContent, nil)
	dispatch()
	// Another account's allowed message gives the reader a deterministic barrier.
	charlie := roomTestSession(t, ctx, first, Player, "game")
	roomTestRequest(t, ctx, entry, http.MethodPost, join, charlie.AccessToken, "", http.StatusOK, nil)
	_, allowed := openChatDelivery(t, ctx, entry, charlie, path, chatTemporary)
	marker := requestChatDelivery(t, ctx, entry, charlie, path, allowed, rand.Text(), "allowed barrier", http.StatusOK)
	dispatch()
	if got := nextChatDelivery(t, receiving.reader); got.Sequence != marker.Sequence || got.Message.Sender != charlie.ID {
		t.Fatalf("delivery after block included an unauthorized payload: %+v", got)
	}
}

func TestPostgresChatLiveRoomUsesCurrentTransportLink(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	mode := useMatchPolicy("chat-delivery-room-"+rand.Text(), MatchPolicy{})
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }
	cluster := rand.Text() + rand.Text()
	_, entry, _ := lateRoomTestHost(t, ctx, entryStore, cluster, mode, "", nil)
	owner, worker, transport := lateRoomTestHost(t, ctx, workerStore, cluster, mode, "", nil)
	player, character := roomTestPlayer(t, ctx, entryStore)
	view, err := owner.create(ctx, player.ID, roomdirectory.CreateRoom{Name: "Chat delivery link", Mode: mode.Key}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := owner.Reserve(ctx, view.ID, []Character{character})
	if err != nil || len(grants) != 1 {
		t.Fatalf("reserve test room: %v", err)
	}
	ticket, err := base64.RawURLEncoding.DecodeString(grants[0].Ticket)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/chat/room/" + view.ID
	query := "?character_id=" + character.ID
	roomTestRequest(t, ctx, entry, http.MethodGet, path+"/presence/live"+query+"&delivery=temporary",
		player.AccessToken, "", http.StatusForbidden, nil)

	first := takeRoomChatSeat(t, ctx, transport, 1, &wire.Join{Room: view.ID, Ticket: ticket})
	feed, subscription := openChatDelivery(t, ctx, entry, player, path, chatTemporary, character.ID)
	send := func(host *httptest.Server, subscription, body string, status int) ChatLiveSendReceipt {
		t.Helper()
		var receipt ChatLiveSendReceipt
		callChatJSON(t, ctx, host, player, http.MethodPost, path+"/presence/messages"+query, rand.Text(),
			map[string]string{"subscription_id": subscription, "body": body}, status, &receipt)
		return receipt
	}
	deliver := func() {
		t.Helper()
		if err := entry.Config.Handler.(*API).pollLive(ctx); err != nil {
			t.Fatal(err)
		}
	}
	initial := send(entry, subscription, "before transport takeover", http.StatusOK)
	deliver()
	if got := nextChatDelivery(t, feed.reader); got.Sequence != initial.Sequence || got.Message.Channel != view.ID {
		t.Fatalf("wrong routed room payload: %+v", got)
	}
	// This event commits while the original GNS link is valid. A replacement
	// invalidates that stream without reassigning an actor or a room.
	send(entry, subscription, "queued for previous link", http.StatusOK)
	resumed := takeRoomChatSeat(t, ctx, transport, 2, &wire.Join{Room: view.ID, ResumeToken: first.GetResumeToken()})
	if resumed.GetActorId() != first.GetActorId() {
		t.Fatal("transport resume unexpectedly changed the actor")
	}
	if err := owner.refreshRoomChatPresence(ctx); err != nil {
		t.Fatal(err)
	}
	deliver()
	if event, _ := nextChatLiveEvent(t, feed.reader); event != "revoked" {
		t.Fatalf("previous room link received queued event %s after takeover", event)
	}
	assertPresenceStreamClosed(t, feed.reader)
	send(entry, subscription, "old feed after transport resume", http.StatusForbidden)
	replacement, next := openChatDelivery(t, ctx, entry, player, path, chatTemporary, character.ID)
	last := send(worker, next, "after transport takeover", http.StatusOK)
	deliver()
	if got := nextChatDelivery(t, replacement.reader); got.Sequence != last.Sequence || got.Message.Body != "after transport takeover" {
		t.Fatalf("replacement feed inherited earlier room deliveries: %+v", got)
	}
}

func openChatDelivery(t *testing.T, ctx context.Context, host *httptest.Server, session Session, path string, mode chatDeliveryMode, character ...string) (chatPresenceFixtureStream, string) {
	t.Helper()
	endpoint := path + "/presence/live?delivery=" + string(mode)
	if len(character) != 0 {
		endpoint += "&character_id=" + character[0]
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	response, err := host.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("typed chat failed to join: status %d %s", response.StatusCode, body)
	}
	feed := chatPresenceFixtureStream{response.Body, bufio.NewReader(response.Body)}
	var snapshot chatPresenceSnapshot
	readPresenceEvent(t, feed.reader, "snapshot", &snapshot)
	if snapshot.Self.AccountID != session.ID || len(snapshot.SubscriptionID) != 26 || snapshot.Delivery != mode ||
		snapshot.SubscriptionID == snapshot.Self.ID || snapshot.SubscriptionID == session.SessionID {
		t.Fatalf("invalid typed chat snapshot %+v", snapshot)
	}
	return feed, snapshot.SubscriptionID
}

func nextChatLiveEvent(t *testing.T, stream *bufio.Reader) (string, string) {
	t.Helper()
	var event string
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			t.Fatalf("chat stream ended waiting for a delivery or revocation: %v", err)
		}
		value := strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(value, "event: "); ok {
			event = name
		}
		if data, ok := strings.CutPrefix(value, "data: "); ok && event != "members" {
			return event, data
		}
	}
}

func nextChatDelivery(t *testing.T, stream *bufio.Reader) ChatDelivery {
	t.Helper()
	event, data := nextChatLiveEvent(t, stream)
	var payload struct{ Messages []ChatDelivery }
	if err := json.Unmarshal([]byte(data), &payload); event != "messages" || err != nil || len(payload.Messages) != 1 {
		t.Fatalf("wanted one chat delivery, got event=%q data=%q err=%v", event, data, err)
	}
	return payload.Messages[0]
}

func requestChatDelivery(t *testing.T, ctx context.Context, host *httptest.Server, session Session, path, subscription, key, body string, want int) ChatLiveSendReceipt {
	t.Helper()
	var receipt ChatLiveSendReceipt
	callChatJSON(t, ctx, host, session, http.MethodPost, path+"/presence/messages", key,
		map[string]string{"subscription_id": subscription, "body": body}, want, &receipt)
	return receipt
}

func callChatJSON(t *testing.T, ctx context.Context, host *httptest.Server, session Session, method, path, key string, input any, want int, output any) {
	t.Helper()
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, method, host.URL+path, strings.NewReader(string(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	response, err := host.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		detail, _ := io.ReadAll(response.Body)
		t.Fatalf("%s %s status = %d, want %d: %s", method, path, response.StatusCode, want, detail)
	}
	if output != nil && want == http.StatusOK {
		if err := json.NewDecoder(response.Body).Decode(output); err != nil {
			t.Fatal(err)
		}
	}
}
