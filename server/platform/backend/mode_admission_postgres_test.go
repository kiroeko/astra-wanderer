package backend

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"google.golang.org/protobuf/proto"
)

func TestPostgresModeAdmissionAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	mode, otherMode := useMatchPolicy(rand.Text(), MatchPolicy{}), useMatchPolicy(rand.Text(), MatchPolicy{})
	mode.Options.Config.MaxPlayers = 5
	var steps atomic.Uint64
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return admissionTestWorld{steps: &steps}, nil }
	key := rand.Text() + rand.Text()
	_, entry := placementTestHost(t, ctx, first, key, HostClusterOptions{}, 8, 8, mode, otherMode)
	workerRooms, worker, transport := lateRoomTestHost(t, ctx, second, key, mode, "west", nil)

	owner, _ := roomTestPlayer(t, ctx, first)
	retained, retainedCharacter := roomTestPlayer(t, ctx, first)
	visitor, visitorCharacter := roomTestPlayer(t, ctx, first)
	matcher, matchCharacter := roomTestPlayer(t, ctx, first)
	expiring, expiringCharacter := roomTestPlayer(t, ctx, first)
	operator := roomTestSession(t, ctx, first, Operator, "operator")
	room, err := workerRooms.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Admission fixture", Mode: mode.Key}, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	local, exists := workerRooms.localRoom(room.ID)
	if !exists {
		t.Fatal("worker is missing the room it created")
	}
	reserveURL := "/v1/rooms/" + room.ID + "/reservations"
	characterJSON := func(character Character) string { return fmt.Sprintf(`{"character_id":%q}`, character.ID) }
	var retainedGrant, shortGrant admission.Grant
	roomTestRequest(t, ctx, entry, http.MethodPost, reserveURL, retained.AccessToken, characterJSON(retainedCharacter), 201, &retainedGrant)
	short := time.Second
	if err := local.UpdateAdmission(ctx, netcode.AdmissionUpdate{ReservationTTL: &short}); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodPost, reserveURL, expiring.AccessToken, characterJSON(expiringCharacter), 201, &shortGrant)
	normal := netcode.DefaultReservationTTL
	if err := local.UpdateAdmission(ctx, netcode.AdmissionUpdate{ReservationTTL: &normal}); err != nil {
		t.Fatal(err)
	}

	// Preserve an already queued placement without letting submit's inline sweep run it.
	entryMatcher := &entry.Config.Handler.(*API).matcher
	work := matchmaking.Request{Mode: mode.Key, CharacterID: matchCharacter.ID, RoomID: room.ID}
	var before matchmaking.Status
	err = entryMatcher.queue().Gate(ctx, matchmaking.ModeGate(mode.Key), time.Second, func() error {
		before = submitMatchPolicy(t, ctx, entry, matcher, work)
		return nil
	})
	if err != nil || before.State != "queued" || before.Grant != nil {
		t.Fatalf("did not preserve a waiting placement: %+v, %v", before, err)
	}
	if ticket := loadMatchPolicyTicket(t, ctx, worker, matcher); ticket.State != "allocating" || ticket.Batch == "" {
		t.Fatalf("fixture did not commit an allocating batch: %+v", ticket)
	}
	const modesURL = "/v1/admin/runtime-settings/modes"
	roomTestRequest(t, ctx, entry, http.MethodGet, modesURL, visitor.AccessToken, "", 403, nil)
	pauseKey := rand.Text()
	setModeAdmissionTest(t, ctx, entry, operator, modesURL+"/"+mode.Key, pauseKey, true, 200)
	var policies []admission.State
	roomTestRequest(t, ctx, worker, http.MethodGet, modesURL, operator.AccessToken, "", 200, &policies)
	if len(policies) != 1 || policies[0].Mode != mode.Key || !policies[0].Paused || policies[0].ChangedAt == nil {
		t.Fatalf("another host did not see the committed pause: %+v", policies)
	}
	setModeAdmissionTest(t, ctx, worker, operator, modesURL+"/"+mode.Key, pauseKey, true, 200)
	setModeAdmissionTest(t, ctx, worker, operator, modesURL+"/"+mode.Key, pauseKey, false, 409)

	denied := func(host *httptest.Server, session Session, url, body string) {
		t.Helper()
		var failure struct{ Code string }
		roomTestRequest(t, ctx, host, http.MethodPost, url, session.AccessToken, body, 409, &failure)
		if failure.Code != "mode_paused" {
			t.Fatalf("%s returned unexpected refusal %q", url, failure.Code)
		}
	}
	for _, host := range []*httptest.Server{entry, worker} {
		denied(host, visitor, reserveURL, characterJSON(visitorCharacter))
		denied(host, visitor, "/v1/rooms", fmt.Sprintf(`{"mode":%q,"name":"Must not allocate"}`, mode.Key))
		denied(host, visitor, "/v1/rooms/join", fmt.Sprintf(`{"mode":%q,"character_id":%q}`, mode.Key, visitorCharacter.ID))
		denied(host, visitor, "/v1/rooms/join-or-create", fmt.Sprintf(`{"mode":%q,"character_id":%q}`, mode.Key, visitorCharacter.ID))
		denied(host, visitor, "/v1/matchmaking", fmt.Sprintf(`{"mode":%q,"character_id":%q}`, mode.Key, visitorCharacter.ID))
		if err := host.Config.Handler.(*API).matcher.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pending := matchConfirmationStatus(t, ctx, worker, matcher)
	if pending.State != "queued" || pending.ID != before.ID || !pending.ExpiresAt.Equal(before.ExpiresAt) || pending.Grant != nil {
		t.Fatalf("paused scheduler changed the existing ticket: before %+v after %+v", before, pending)
	}
	var rooms, seats int
	err = first.db.QueryRowContext(ctx, `SELECT COUNT(*), (SELECT COUNT(*) FROM hosted_seats WHERE room_id = $1)
        FROM hosted_rooms WHERE mode_key = $2`, room.ID, mode.Key).Scan(&rooms, &seats)
	if err != nil || rooms != 1 || seats != 2 {
		t.Fatalf("pause allocated a room or granted a new seat: rooms %d seats %d, %v", rooms, seats, err)
	}
	var unrelated roomdirectory.RoomView
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms", visitor.AccessToken,
		fmt.Sprintf(`{"mode":%q,"name":"Still accepting"}`, otherMode.Key), 201, &unrelated)
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/"+unrelated.ID+"/reservations", visitor.AccessToken,
		characterJSON(visitorCharacter), 201, nil)

	var replay admission.Grant
	roomTestRequest(t, ctx, entry, http.MethodPost, reserveURL, retained.AccessToken, characterJSON(retainedCharacter), 201, &replay)
	if replay.Ticket != retainedGrant.Ticket || !replay.ExpiresAt.Equal(retainedGrant.ExpiresAt) {
		t.Fatalf("pause reissued an existing ticket: %+v vs %+v", replay, retainedGrant)
	}
	credential, err := base64.RawURLEncoding.DecodeString(retainedGrant.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	welcome := joinModeAdmissionTest(t, ctx, transport, 1, room.ID, credential, nil)
	if len(welcome.GetResumeToken()) == 0 {
		t.Fatal("joined seat is missing its reconnect token")
	}
	advance := steps.Load()
	analyticsEventually(t, ctx, func() bool { return steps.Load() > advance })
	transport.input <- netcode.TransportEvent{Connection: 1, Kind: netcode.Disconnected}
	analyticsEventually(t, ctx, func() bool { return local.Occupancy().Reconnecting == 1 })
	resumed := joinModeAdmissionTest(t, ctx, transport, 2, room.ID, nil, welcome.GetResumeToken())
	if resumed.GetActorId() != welcome.GetActorId() {
		t.Fatalf("reconnect during pause replaced the actor: %v vs %v", resumed, welcome)
	}
	analyticsEventually(t, ctx, func() bool { return time.Now().After(shortGrant.ExpiresAt) })
	denied(entry, expiring, reserveURL, characterJSON(expiringCharacter))

	setModeAdmissionTest(t, ctx, worker, operator, modesURL+"/"+mode.Key, rand.Text(), false, 200)
	// Replaying a pause receipt from before resume must not pause the mode again.
	setModeAdmissionTest(t, ctx, entry, operator, modesURL+"/"+mode.Key, pauseKey, true, 200)
	if err := entryMatcher.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	placed := matchConfirmationStatus(t, ctx, worker, matcher)
	if placed.State != "matched" || placed.ID != before.ID || placed.Grant == nil || placed.Grant.Room.ID != room.ID {
		t.Fatalf("resume did not place the original matching ticket: %+v", placed)
	}
	var pauses, resumes int
	err = second.db.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE details->'change'->>'paused' = 'true'),
        COUNT(*) FILTER (WHERE details->'change'->>'paused' = 'false')
        FROM audit_log WHERE action = 'set_mode_admission' AND target = $1 AND actor_id = $2`, mode.Key, operator.ID).Scan(&pauses, &resumes)
	if err != nil || pauses != 1 || resumes != 1 {
		t.Fatalf("cross-host request replay duplicated audit: pauses %d resumes %d, %v", pauses, resumes, err)
	}
}

func TestPostgresModeAdmissionFencesInFlightHostAllocation(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{})
	key := rand.Text() + rand.Text()
	_, entry := placementTestHost(t, ctx, entryStore, key, HostClusterOptions{}, 8, 8, mode)
	worker, _ := placementTestHost(t, ctx, workerStore, key, HostClusterOptions{}, 8, 8, mode)
	owner, _ := roomTestPlayer(t, ctx, entryStore)
	operator := roomTestSession(t, ctx, entryStore, Operator, "operator")
	blocker, err := entryStore.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var pid int
	if err := blocker.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM room_hosts WHERE id = $1 FOR UPDATE`, worker.node.ID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	candidate := make(chan error, 1)
	go func() {
		_, err := worker.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Parked host allocation", Mode: mode.Key}, rand.Text(), false)
		candidate <- err
	}()
	analyticsEventually(t, ctx, func() bool {
		var blocked bool
		err := entryStore.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
            WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	// The worker cleared its optimistic read while the mode was open. The
	// operator can still commit the pause before the hosted room transaction.
	setModeAdmissionTest(t, ctx, entry, operator, "/v1/admin/runtime-settings/modes/"+mode.Key, rand.Text(), true, 200)
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-candidate:
		if !errors.Is(err, admission.ErrPaused) {
			t.Fatalf("in-flight host allocation escaped the committed pause: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var count int
	err = workerStore.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_rooms WHERE mode_key = $1`, mode.Key).Scan(&count)
	if err != nil || count != 0 || len(worker.List(owner.ID, mode.Key, true)) != 0 {
		t.Fatalf("paused allocation leaked a room: directory count %d, %v", count, err)
	}
}

type admissionTestWorld struct {
	lateRoomWorld
	steps *atomic.Uint64
}

func (w admissionTestWorld) Step(input netcode.TickInput, history netcode.History) (netcode.Frame, error) {
	w.steps.Add(1)
	return w.lateRoomWorld.Step(input, history)
}

func setModeAdmissionTest(t *testing.T, ctx context.Context, host *httptest.Server, actor Session, path, key string, pause bool, want int) {
	t.Helper()
	body := fmt.Sprintf(`{"paused":%t,"reason":"Admission verification"}`, pause)
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, host.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+actor.AccessToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", key)
	response, err := host.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		t.Fatalf("PUT %s returned %d, want %d", path, response.StatusCode, want)
	}
}

func joinModeAdmissionTest(t *testing.T, ctx context.Context, transport *lateRoomWire, connection netcode.Connection,
	room string, ticket, resume []byte) *wire.Welcome {
	t.Helper()
	payload, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{
		Join: &wire.Join{Version: netcode.ProtocolVersion, Room: room, Ticket: ticket, ResumeToken: resume},
	}})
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
		t.Fatalf("real-time credential failed: %s", reply.packet)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return nil
}
