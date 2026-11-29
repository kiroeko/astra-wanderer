package backend

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"google.golang.org/protobuf/proto"
)

func TestPostgresRoomChatPresenceRequiresCurrentLink(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	mode := useMatchPolicy("room-chat-"+rand.Text(), MatchPolicy{})
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }
	key := rand.Text() + rand.Text()
	_, entryHTTP, _ := lateRoomTestHost(t, ctx, entryStore, key, mode, "", nil)
	worker, workerHTTP, transport := lateRoomTestHost(t, ctx, workerStore, key, mode, "", nil)
	entry, authority := entryHTTP.Config.Handler.(*API), workerHTTP.Config.Handler.(*API)
	owner, character := roomTestPlayer(t, ctx, entryStore)
	outsider, _ := roomTestPlayer(t, ctx, entryStore)
	room, err := worker.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Channel link fixture", Mode: mode.Key}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := worker.Reserve(ctx, room.ID, []Character{character})
	if err != nil || len(grants) != 1 {
		t.Fatalf("reserve a room seat: %v", err)
	}
	if link, err := entry.roomChatPresence(ctx, owner.ID, room.ID, character.ID); link != "" || !errors.Is(err, ErrForbidden) {
		t.Fatalf("a reservation authorized chat presence: %q, %v", link, err)
	}
	roomTestRequest(t, ctx, workerHTTP, http.MethodGet, "/internal/v1/rooms/"+room.ID+"/chat-presence", owner.AccessToken, "", http.StatusForbidden, nil)
	ticket, err := base64.RawURLEncoding.DecodeString(grants[0].Ticket)
	if err != nil {
		t.Fatal(err)
	}
	claim, ok := worker.localRoom(room.ID)
	if !ok {
		t.Fatal("presence fixture room disappeared")
	}
	awaitLink := func(state netcode.MemberState, revision uint64) {
		t.Helper()
		for {
			members := claim.Members()
			if len(members) == 1 && members[0].State == state && members[0].LinkVersion == revision {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("room never reached %s link generation %d: %v", state, revision, members)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	joined := takeRoomChatSeat(t, ctx, transport, 1, &wire.Join{Room: room.ID, Ticket: ticket})
	awaitLink(netcode.MemberConnected, 1)
	read := func(host *API) string {
		t.Helper()
		binding, err := host.roomChatPresence(ctx, owner.ID, room.ID, character.ID)
		if err != nil || binding == "" {
			t.Fatalf("read authoritative connection: %q, %v", binding, err)
		}
		return binding
	}
	first := read(entry)
	if local := read(authority); first != local {
		t.Fatal("room entry and authority returned different link generations")
	}
	if link, err := entry.roomChatPresence(ctx, outsider.ID, room.ID, character.ID); link != "" || !errors.Is(err, ErrNotFound) {
		t.Fatalf("an outsider claimed another account's connected character: %q, %v", link, err)
	}
	topic := chatPresenceTopic(chatChannel{scope: "room", key: room.ID})
	version := func() uint64 {
		t.Helper()
		values := map[string]uint64{topic: 0}
		if err := entryStore.liveVersions(ctx, values); err != nil {
			t.Fatal(err)
		}
		return values[topic]
	}
	before := version()
	resumed := takeRoomChatSeat(t, ctx, transport, 2, &wire.Join{Room: room.ID, ResumeToken: joined.GetResumeToken()})
	awaitLink(netcode.MemberConnected, 2)
	if resumed.GetActorId() != joined.GetActorId() {
		t.Fatal("transport takeover unexpectedly allocated another actor")
	}
	second := read(entry)
	if first == second {
		t.Fatal("a transport takeover reused the previous presence link")
	}
	if err := worker.refreshRoomChatPresence(ctx); err != nil {
		t.Fatal(err)
	}
	if after := version(); after != before+1 {
		t.Fatalf("link replacement did not advance the watched topic once: %d to %d", before, after)
	}
	transport.input <- netcode.TransportEvent{Connection: 2, Kind: netcode.Disconnected}
	awaitLink(netcode.MemberReconnecting, 2)
	if link, err := entry.roomChatPresence(ctx, owner.ID, room.ID, character.ID); link != "" || !errors.Is(err, ErrForbidden) {
		t.Fatalf("a reconnect hold authorized chat presence: %q, %v", link, err)
	}
	if roster, err := entry.roomChatMembers(ctx, room.ID); err != nil || len(roster) != 0 {
		t.Fatalf("the room roster included a disconnected character: %v, %v", roster, err)
	}
	if err := worker.refreshRoomChatPresence(ctx); err != nil {
		t.Fatal(err)
	}
	if err := worker.refreshRoomChatPresence(ctx); err != nil {
		t.Fatal(err)
	}
	if after := version(); after != before+2 {
		t.Fatalf("disconnect or unchanged roster emitted the wrong number of notices: %d to %d", before, after)
	}
}

func TestPostgresRoomChatPresenceSurvivesRemoteProbeFailure(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	mode := useMatchPolicy("chat-probe-"+rand.Text(), MatchPolicy{})
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }
	key := rand.Text() + rand.Text()
	_, entryHTTP, _ := lateRoomTestHost(t, ctx, entryStore, key, mode, "", nil)
	entry := entryHTTP.Config.Handler.(*API)
	var unavailable atomic.Bool
	var failures atomic.Int32
	worker, _, transport := lateRoomTestHost(t, ctx, workerStore, key, mode, "", func(api *API) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if unavailable.Load() && strings.HasSuffix(r.URL.Path, "/chat-presence") {
				failures.Add(1)
				api.writeError(w, r.URL.Path, roomdirectory.ErrUnavailable)
				return
			}
			api.ServeHTTP(w, r)
		})
	})
	owner, character := roomTestPlayer(t, ctx, entryStore)
	peer, companion := roomTestPlayer(t, ctx, entryStore)
	room, err := worker.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Channel probe fixture", Mode: mode.Key}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	awaitConnection := func(character string, connected bool) {
		t.Helper()
		for worker.connectedTo(room.ID, character) != connected {
			select {
			case <-ctx.Done():
				t.Fatalf("authoritative room did not report connection state %v: %v", connected, ctx.Err())
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	open := func(player Session, member Character, connection netcode.Connection) (chatPresenceFixtureStream, chatPresenceFixtureSnapshot) {
		t.Helper()
		grants, err := worker.Reserve(ctx, room.ID, []Character{member})
		if err != nil || len(grants) != 1 {
			t.Fatalf("reserve a room seat: %v", err)
		}
		ticket, err := base64.RawURLEncoding.DecodeString(grants[0].Ticket)
		if err != nil {
			t.Fatal(err)
		}
		takeRoomChatSeat(t, ctx, transport, connection, &wire.Join{Room: room.ID, Ticket: ticket})
		awaitConnection(member.ID, true)
		path := chatPresenceFixturePath("room", room.ID) + "?character_id=" + member.ID
		return openChatPresenceFixture(t, ctx, entryHTTP, path, player)
	}
	first, initial := open(owner, character, 1)
	assertChatPresenceFixtureSet(t, initial.Members, initial.Self)
	topic := chatPresenceTopic(chatChannel{scope: "room", key: room.ID})
	poll := func() {
		t.Helper()
		pollCtx, done := context.WithTimeout(ctx, time.Second)
		defer done()
		if err := markLive(pollCtx, entryStore.db, topic); err != nil {
			t.Fatal(err)
		}
		if _, err := entry.refreshLive(pollCtx, map[string]struct{}{topic: {}}, false); err != nil && !unavailable.Load() {
			t.Fatal(err)
		}
	}
	poll()
	unavailable.Store(true)
	poll()
	if failures.Load() == 0 {
		t.Fatal("the targeted room update did not exercise the injected remote failure")
	}
	entry.live.mu.Lock()
	group := entry.live.chatGroups[chatPresenceKey{scope: "room", channel: room.ID}]
	entry.live.mu.Unlock()
	if group == nil {
		t.Fatal("a transient remote failure removed the live channel")
	}
	if roster := group.roster.Load(); roster == nil || roster.sessions[owner.SessionID].member.ID != initial.Self.ID {
		t.Fatal("a transient remote failure replaced the valid room projection")
	}
	unavailable.Store(false)
	second, joined := open(peer, companion, 2)
	assertChatPresenceFixtureSet(t, joined.Members, initial.Self, joined.Self)
	poll()
	// A terminal event issued during the failed probe would appear before this join.
	assertChatPresenceFixtureDelta(t, first.reader, []chatPresenceFixtureMember{joined.Self}, nil)

	transport.input <- netcode.TransportEvent{Connection: 1, Kind: netcode.Disconnected}
	awaitConnection(character.ID, false)
	poll()
	assertChatPresenceFixtureRevoked(t, first.reader)
	assertChatPresenceFixtureDelta(t, second.reader, nil, []chatPresenceFixtureMember{initial.Self})
}

func takeRoomChatSeat(t *testing.T, ctx context.Context, transport *lateRoomWire, connection netcode.Connection, join *wire.Join) *wire.Welcome {
	t.Helper()
	join.Version = netcode.ProtocolVersion
	payload, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{Join: join}})
	if err != nil {
		t.Fatal(err)
	}
	transport.input <- netcode.TransportEvent{Connection: connection, Kind: netcode.Connected}
	transport.input <- netcode.TransportEvent{Connection: connection, Kind: netcode.Message, Data: payload}
	select {
	case reply := <-transport.output:
		if welcome := reply.packet.GetWelcome(); reply.connection == connection && welcome != nil {
			return welcome
		}
		t.Fatalf("room rejected presence fixture connection: %v", reply.packet)
	case <-ctx.Done():
		t.Fatal("room did not answer the presence fixture connection")
	}
	return nil
}
