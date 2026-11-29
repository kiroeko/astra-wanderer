package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresFilteredRoomLobbyAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, second, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	entryAPI, workerAPI := entry.Config.Handler.(*API), worker.Config.Handler.(*API)
	go entryAPI.RunLive(ctx)
	go workerAPI.RunLive(ctx)
	owner := roomTestSession(t, ctx, store, Player, "game")
	reader := roomTestSession(t, ctx, store, Player, "game")
	phaseA, phaseB := rand.Text(), rand.Text()
	create := func(host *Rooms, name, phase string, hidden bool) roomdirectory.RoomView {
		t.Helper()
		room, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{
			Name: name, Mode: "listing", Unlisted: hidden, Labels: map[string]string{"phase": phase},
		}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return room
	}
	a := create(second, "A", phaseA, false)
	b := create(second, "B", phaseB, false)
	hidden := create(second, "Hidden", phaseA, true)
	if hidden.ID == "" {
		t.Fatal("hidden test room missing")
	}

	aStream, stopA := openLobbyStream(t, ctx, entry, owner, phaseA)
	aShared, stopShared := openLobbyStream(t, ctx, entry, reader, phaseA)
	defer stopShared()
	bStream, stopB := openLobbyStream(t, ctx, worker, reader, phaseB)
	defer stopB()
	for _, stream := range []*bufio.Reader{aStream, aShared} {
		if baseline := readLobbyStream(t, stream, "rooms_snapshot"); len(baseline.Rooms) != 1 || baseline.Rooms[0].ID != a.ID {
			t.Fatalf("baseline leaked an unlisted room or ignored its filter: %+v", baseline)
		}
	}
	if baseline := readLobbyStream(t, bStream, "rooms_snapshot"); len(baseline.Rooms) != 1 || baseline.Rooms[0].ID != b.ID {
		t.Fatalf("second filter baseline was wrong: %+v", baseline)
	}
	entryAPI.live.mu.Lock()
	groups := len(entryAPI.live.lobbies)
	entryAPI.live.mu.Unlock()
	if groups != 1 {
		t.Fatalf("identical filters did not share one group: %d", groups)
	}
	if err := second.directory.renew(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := second.UpdateListing(ctx, a.ID, owner.ID, false, roomdirectory.RoomListingUpdate{Labels: map[string]string{"phase": phaseB}}); err != nil {
		t.Fatal(err)
	}
	for _, stream := range []*bufio.Reader{aStream, aShared} {
		if patch := readLobbyStream(t, stream, "rooms_patch"); !slices.Equal(patch.Remove, []string{a.ID}) || len(patch.Upsert) != 0 {
			t.Fatalf("room leaving a filter did not produce an isolated removal: %+v", patch)
		}
	}
	if patch := readLobbyStream(t, bStream, "rooms_patch"); len(patch.Upsert) != 1 || patch.Upsert[0].ID != a.ID ||
		!slices.Equal(patch.Order, []string{a.ID, b.ID}) {
		t.Fatalf("room entering the other filter did not produce an added room in order: %+v", patch)
	}
	stopA()
	reopened, stopReopened := openLobbyStream(t, ctx, entry, owner, phaseB)
	defer stopReopened()
	if baseline := readLobbyStream(t, reopened, "rooms_snapshot"); len(baseline.Rooms) != 2 ||
		baseline.Rooms[0].ID != a.ID || baseline.Rooms[1].ID != b.ID {
		t.Fatalf("changing filters did not rebuild the current view: %+v", baseline)
	}

	newCapacity := 4
	if _, err := second.UpdateAdmission(ctx, b.ID, owner.ID, false, RoomAdmissionUpdate{Capacity: &newCapacity}); err != nil {
		t.Fatal(err)
	}
	if patch := readLobbyStream(t, reopened, "rooms_patch"); len(patch.Upsert) != 1 || patch.Upsert[0].Capacity != 4 ||
		patch.Upsert[0].ID != b.ID || len(patch.Remove) != 0 || patch.Order != nil {
		t.Fatalf("same-filter update should touch only the changed room: %+v", patch)
	}
	unlisted := true
	if _, err := second.UpdateListing(ctx, a.ID, owner.ID, false, roomdirectory.RoomListingUpdate{Unlisted: &unlisted}); err != nil {
		t.Fatal(err)
	}
	if patch := readLobbyStream(t, reopened, "rooms_patch"); !slices.Equal(patch.Remove, []string{a.ID}) ||
		len(patch.Upsert) != 0 || !slices.Equal(patch.Order, []string{b.ID}) {
		t.Fatalf("unlisting did not remove the room even for the owner: %+v", patch)
	}
	// Let a host lease expire without a lobby notification. The periodic
	// comparison on the other host must remove the last visible room.
	versions := map[string]uint64{roomdirectory.Topic: 0}
	if err := store.liveVersions(ctx, versions); err != nil {
		t.Fatal(err)
	}
	before := versions[roomdirectory.Topic]
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`,
		second.node.ID); err != nil {
		t.Fatal(err)
	}
	if patch := readLobbyStream(t, reopened, "rooms_patch"); !slices.Equal(patch.Remove, []string{b.ID}) || len(patch.Upsert) != 0 {
		t.Fatalf("periodic recovery did not remove the expired listing: %+v", patch)
	}
	if err := store.liveVersions(ctx, versions); err != nil || before != versions[roomdirectory.Topic] {
		t.Fatalf("expiry recovery test unexpectedly received a directory topic revision: %v %v", versions, err)
	}
}

type roomLobbyTestEvent struct {
	Rooms  []roomdirectory.RoomView
	Upsert []roomdirectory.RoomView
	Remove []string
	Order  []string
}

func openLobbyStream(t *testing.T, ctx context.Context, server *httptest.Server, player Session, phase string) (*bufio.Reader, func()) {
	t.Helper()
	stream, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(stream, http.MethodGet,
		server.URL+"/v1/rooms/live?mode=listing&sort=name&label.phase="+phase, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+player.AccessToken)
	// Each SSE connection replaces the prior projection.
	req.Header.Set("Last-Event-ID", "99")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("room lobby returned HTTP %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return bufio.NewReader(resp.Body), func() { cancel(); _ = resp.Body.Close() }
}

func readLobbyStream(t *testing.T, stream *bufio.Reader, want string) roomLobbyTestEvent {
	t.Helper()
	var event string
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			t.Fatalf("reading %s from lobby SSE: %v", want, err)
		}
		line = strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(line, "event: "); ok {
			event = value
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			var update roomLobbyTestEvent
			if err := json.Unmarshal([]byte(data), &update); err != nil || event != want {
				t.Fatalf("wanted SSE %s, got %s : %s (%v)", want, event, data, err)
			}
			return update
		}
	}
}
