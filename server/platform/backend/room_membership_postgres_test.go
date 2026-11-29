package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"google.golang.org/protobuf/proto"
)

type openMembershipWorker func(*testing.T, context.Context, *Store, string, Mode, *PlatformEvents) (*Rooms, *httptest.Server, dialMembershipSeat)
type dialMembershipSeat func(room string, ticket, resume []byte) (*wire.Welcome, func())

func TestPostgresRoomMembershipAcrossHosts(t *testing.T) {
	checkRoomMembershipAcrossHosts(t, func(t *testing.T, ctx context.Context, store *Store, key string, mode Mode, events *PlatformEvents) (*Rooms, *httptest.Server, dialMembershipSeat) {
		rooms, server, transport := lateRoomTestHost(t, ctx, store, key, mode, "", membershipLifecycleFixture(events))
		var next netcode.Connection
		return rooms, server, func(room string, ticket, resume []byte) (*wire.Welcome, func()) {
			next++
			connected := next
			disconnect := func() {
				transport.input <- netcode.TransportEvent{Connection: connected, Kind: netcode.Disconnected}
			}
			payload, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{
				Join: &wire.Join{Version: netcode.ProtocolVersion, Room: room, Ticket: ticket, ResumeToken: resume},
			}})
			if err != nil {
				t.Fatal(err)
			}
			transport.input <- netcode.TransportEvent{Connection: connected, Kind: netcode.Connected}
			transport.input <- netcode.TransportEvent{Connection: connected, Kind: netcode.Message, Data: payload}
			for {
				select {
				case reply := <-transport.output:
					if reply.connection != connected {
						continue // A previously closed room can still drain older replies.
					}
					welcome := reply.packet.GetWelcome()
					if welcome == nil {
						t.Fatalf("room denied membership fixture join: %s", reply.packet)
					}
					return welcome, disconnect
				case <-ctx.Done():
					t.Fatal("room did not answer membership fixture join")
					return nil, disconnect
				}
			}
		}
	})
}

func membershipLifecycleFixture(events *PlatformEvents) func(*API) http.Handler {
	return func(api *API) http.Handler {
		api.events, api.rooms.events = events, events
		return api
	}
}

func checkRoomMembershipAcrossHosts(t *testing.T, startWorker openMembershipWorker) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
	defer cancel()
	observations := make(chan PlatformEvent, 20)
	events, err := NewPlatformEvents(ctx, PlatformEventOptions{Handlers: []PlatformEventHandler{
		func(_ context.Context, event PlatformEvent) error {
			if event.Realtime != nil && event.Realtime.Transport == RealtimeRoomMembersSSE {
				observations <- event
			}
			return nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); events.Wait() }()
	owner, first := roomTestPlayer(t, ctx, entryStore)
	peer, second := roomTestPlayer(t, ctx, entryStore)
	hidden, third := roomTestPlayer(t, ctx, entryStore)
	outsider, fourth := roomTestPlayer(t, ctx, entryStore)
	alternate, err := InTx(ctx, entryStore, func(tx *sql.Tx) (Session, error) {
		return issueSession(ctx, tx, Identity{Account: owner.Account, SessionID: rand.Text(), Scope: "game"}, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	mode := useMatchPolicy("roster-"+rand.Text(), MatchPolicy{})
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }
	mode.Options.Config.MaxPlayers = 4
	mode.Options.Config.ResumeTicks = mode.Options.Config.TicksPerSecond * 5
	mode.Options.VisibleActor = func(_, _ netcode.ActorState) bool { return false }
	mode.HideRoomMember = func(character Character) bool { return character.ID == third.ID }
	key := rand.Text() + rand.Text()
	_, entry, _ := lateRoomTestHost(t, ctx, entryStore, key, mode, "", membershipLifecycleFixture(events))
	worker, authority, dial := startWorker(t, ctx, workerStore, key, mode, events)
	room, err := worker.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Private membership fixture", Mode: mode.Key, Unlisted: true}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	root := "/v1/rooms/" + room.ID
	path := func(character Character) string { return root + "/members/live?character_id=" + character.ID }
	request := func(h *httptest.Server, session Session, method, url, body string, code int, result any) {
		t.Helper()
		roomTestRequest(t, ctx, h, method, url, session.AccessToken, body, code, result)
	}
	reserve := func(who Session, character Character) []byte {
		t.Helper()
		var grant admission.Grant
		request(entry, who, http.MethodPost, root+"/reservations", fmt.Sprintf(`{"character_id":%q}`, character.ID), 201, &grant)
		data, err := base64.RawURLEncoding.DecodeString(grant.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	ids := make(map[*bufio.Reader]string)
	var observedEnds []*RealtimeSessionEvent
	open := func(h *httptest.Server, session Session, character Character) (*bufio.Reader, roomRosterSnapshot) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.URL+path(character), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+session.AccessToken)
		req.Header.Set("Last-Event-ID", "1")
		resp, err := h.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" ||
			resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("X-Accel-Buffering") != "no" {
			t.Fatalf("unexpected membership stream headers: %d %v", resp.StatusCode, resp.Header)
		}
		stream := bufio.NewReader(resp.Body)
		var snapshot roomRosterSnapshot
		readPresenceEvent(t, stream, "snapshot", &snapshot)
		if snapshot.Room != room.ID || snapshot.Self.Character != character.ID ||
			snapshot.Self.Actor == 0 || snapshot.Members == nil {
			t.Fatalf("invalid snapshot: %+v", snapshot)
		}
		observed := waitRealtimeLifecycle(t, ctx, observations)
		for observed.Realtime.Stage == RealtimeEnded {
			observedEnds = append(observedEnds, observed.Realtime)
			observed = waitRealtimeLifecycle(t, ctx, observations)
		}
		if observed.AccountID != session.ID || observed.SessionID != session.SessionID || observed.Realtime.Node != worker.node.ID ||
			observed.Realtime.Room != room.ID || observed.Realtime.Principal != character.ID || observed.Realtime.Actor != snapshot.Self.Actor ||
			observed.Realtime.Stage != RealtimeStarted || observed.Realtime.Sequence != 1 {
			t.Fatalf("roster observer did not run exactly on the authority: %+v, %+v", observed, observed.Realtime)
		}
		ids[stream] = observed.Realtime.ID
		return stream, snapshot
	}
	assertChanges := func(stream *bufio.Reader, self *roomRosterMember, joins, updates, leaves []roomRosterMember) {
		t.Helper()
		var change roomRosterChanges
		readPresenceEvent(t, stream, "members", &change)
		if (self == nil) != (change.Self == nil) || self != nil && *change.Self != *self ||
			!slices.Equal(joins, change.Joins) || !slices.Equal(updates, change.Updates) || !slices.Equal(leaves, change.Leaves) {
			t.Fatalf("unexpected change: self=%+v joins=%+v updates=%+v leaves=%+v", change.Self, change.Joins, change.Updates, change.Leaves)
		}
	}
	ends := make(map[string]RealtimeEndReason)
	assertRevoked := func(stream *bufio.Reader, reason string) {
		t.Helper()
		var event struct{ Reason string }
		readPresenceEvent(t, stream, "revoked", &event)
		if event.Reason != reason {
			t.Fatalf("expected %s, got %s", reason, event.Reason)
		}
		assertPresenceStreamClosed(t, stream)
		if reason == "session_revoked" {
			ends[ids[stream]] = RealtimeAuthorizationLost
		} else {
			ends[ids[stream]] = RealtimeEndReason(reason)
		}
	}
	request(entry, Session{}, http.MethodGet, path(first), "", 401, nil)
	request(entry, owner, http.MethodHead, path(first), "", 405, nil)
	request(entry, owner, http.MethodGet, path(first)+"&hidden=true", "", 400, nil)
	request(entry, owner, http.MethodGet, path(first)+"&character_id="+first.ID, "", 400, nil)
	ownerTicket := reserve(owner, first)
	request(entry, owner, http.MethodGet, path(first), "", 403, nil)
	request(authority, outsider, http.MethodGet, path(fourth), "", 403, nil)
	ownerWelcome, _ := dial(room.ID, ownerTicket, nil)
	ownerStream, ownerSnapshot := open(entry, owner, first)
	if ownerSnapshot.Epoch != strconv.FormatUint(ownerWelcome.GetBaseline().GetEpoch(), 10) ||
		uint32(ownerSnapshot.Self.Actor) != ownerWelcome.GetActorId() || len(ownerSnapshot.Members) != 0 ||
		ownerSnapshot.Self.State != netcode.MemberConnected {
		t.Fatalf("unexpected owner baseline: %+v", ownerSnapshot)
	}
	request(entry, alternate, http.MethodGet, path(first), "", 403, nil)
	request(entry, outsider, http.MethodGet, path(first), "", 403, nil)
	_, disconnectHidden := dial(room.ID, reserve(hidden, third), nil)
	hiddenStream, hiddenSnapshot := open(entry, hidden, third)
	if !hiddenSnapshot.Self.Hidden || !slices.Equal(hiddenSnapshot.Members, []roomRosterMember{ownerSnapshot.Self}) {
		t.Fatalf("hidden seat saw the wrong roster: %+v", hiddenSnapshot)
	}
	disconnectHidden()
	heldHidden := hiddenSnapshot.Self
	heldHidden.State = netcode.MemberReconnecting
	assertChanges(hiddenStream, &heldHidden, nil, nil, nil)
	request(entry, hidden, http.MethodDelete, root+"/members/"+third.ID, "", 204, nil)
	assertRevoked(hiddenStream, "left")

	peerTicket := reserve(peer, second)
	request(entry, peer, http.MethodGet, path(second), "", 403, nil)
	peerWelcome, disconnectPeer := dial(room.ID, peerTicket, nil)
	peerStream, peerSnapshot := open(authority, peer, second)
	if len(peerWelcome.GetBaseline().GetActors()) != 1 ||
		!slices.Equal(peerSnapshot.Members, []roomRosterMember{ownerSnapshot.Self}) {
		t.Fatalf("roster incorrectly followed AOI: welcome=%s snapshot=%+v", peerWelcome, peerSnapshot)
	}
	// The first event is the visible join. The hidden join, disconnect and
	// leave produced no event on the owner's already-open forwarded stream.
	member := peerSnapshot.Self
	assertChanges(ownerStream, nil, []roomRosterMember{member}, nil, nil)

	disconnectPeer()
	held := member
	held.State = netcode.MemberReconnecting
	assertChanges(ownerStream, nil, nil, []roomRosterMember{held}, nil)
	assertChanges(peerStream, &held, nil, nil, nil)
	recovered, disconnectAgain := dial(room.ID, nil, peerWelcome.GetResumeToken())
	if recovered.GetActorId() != peerWelcome.GetActorId() || recovered.GetBaseline().GetEpoch() != peerWelcome.GetBaseline().GetEpoch() {
		t.Fatal("the resumed seat changed identity")
	}
	assertChanges(ownerStream, nil, nil, []roomRosterMember{member}, nil)
	assertChanges(peerStream, &member, nil, nil, nil)

	started := time.Now()
	disconnectAgain()
	assertChanges(ownerStream, nil, nil, []roomRosterMember{held}, nil)
	assertChanges(peerStream, &held, nil, nil, nil)
	assertChanges(ownerStream, nil, nil, nil, []roomRosterMember{held})
	assertRevoked(peerStream, "left")
	if time.Since(started) < roomMembershipSetup {
		t.Fatal("resume expiry did not prove the stream could outlast the forwarded handshake timeout")
	}
	request(entry, peer, http.MethodGet, path(second), "", 403, nil)

	// Logging out game HTTP revokes the subscription even if the native
	// connection itself is still retained by the room.
	dial(room.ID, reserve(outsider, fourth), nil)
	logoutStream, loggedOut := open(entry, outsider, fourth)
	assertChanges(ownerStream, nil, []roomRosterMember{loggedOut.Self}, nil, nil)
	request(entry, outsider, http.MethodDelete, "/v1/sessions/current", "", 204, nil)
	roomMember, err := workerStore.Character(ctx, owner.ID, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	// An actual seat transition makes the pending session revalidation prompt,
	// without needing to wait until the next roster keepalive.
	if err := worker.Leave(ctx, room.ID, roomMember.ID); err != nil {
		t.Fatal(err)
	}
	assertRevoked(logoutStream, "session_revoked")
	assertRevoked(ownerStream, "left")
	request(entry, outsider, http.MethodGet, path(fourth), "", 401, nil)

	dial(room.ID, reserve(owner, first), nil)
	finalStream, final := open(entry, owner, first)
	if final.Self.Actor == ownerSnapshot.Self.Actor || final.Epoch != ownerSnapshot.Epoch {
		t.Fatalf("fresh admission did not receive a different actor in the same epoch: %+v", final)
	}
	request(entry, owner, http.MethodDelete, root, "", 204, nil)
	assertRevoked(finalStream, "room_closed")
	request(entry, owner, http.MethodGet, path(first), "", 404, nil)

	// The same authority lease that fences the simulation also terminates
	// the roster. Use another room so explicit closure is independently tested.
	room, err = worker.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Membership lease fixture", Mode: mode.Key, Unlisted: true}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	root = "/v1/rooms/" + room.ID
	dial(room.ID, reserve(owner, first), nil)
	fenced, _ := open(entry, owner, first)
	if _, err := workerStore.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = statement_timestamp() - INTERVAL '1 second'
		WHERE id = $1`, worker.node.ID); err != nil {
		t.Fatal(err)
	}
	if err := worker.directory.renew(ctx); !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("expire authoritative lease: %v", err)
	}
	assertRevoked(fenced, "authority_lost")
	request(entry, owner, http.MethodGet, path(first), "", 404, nil)
	for len(observedEnds) < len(ids) {
		observedEnds = append(observedEnds, waitRealtimeLifecycle(t, ctx, observations).Realtime)
	}
	for _, rt := range observedEnds {
		reason, found := ends[rt.ID]
		if !found || rt.EndReason != reason || rt.Sequence != 2 || rt.Node != worker.node.ID || rt.Stage != RealtimeEnded {
			t.Fatalf("invalid or duplicate membership close: %+v", rt)
		}
		delete(ends, rt.ID)
	}
	select {
	case extra := <-observations:
		t.Fatalf("failed or forwarded request emitted extra lifecycle event: %+v", extra.Realtime)
	default:
	}
}
