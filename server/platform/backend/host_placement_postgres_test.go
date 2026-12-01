package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/hoststats"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func placementTestHost(t *testing.T, ctx context.Context, store *Store, key string,
	options HostClusterOptions, maxRooms, maxConnections int, modes ...Mode) (*Rooms, *httptest.Server) {
	t.Helper()
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	config.MaxRooms, config.MaxConnections = maxRooms, maxConnections
	network, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewUnstartedServer(nil)
	var rooms *Rooms
	t.Cleanup(func() {
		httpServer.Close()
		_ = network.Close()
		if rooms != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := rooms.ReleaseHost(cleanup); err != nil {
				t.Errorf("release host %s: %v", rooms.node.ID, err)
			}
		}
	})
	rooms, err = NewRooms(network, roomdirectory.Node{
		ID: rand.Text(), API: "http://" + httpServer.Listener.Addr().String(), UDP: "127.0.0.1:7000",
	}, modes)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishTestCluster(ctx, rooms, store, key, options); err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI(store, rooms, APIOptions{Templates: []CharacterTemplate{
		{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	httpServer.Config.Handler = api
	httpServer.Start()
	go func() { _ = network.Run(ctx) }()
	return rooms, httpServer
}

func requirePlacementHosts(t *testing.T, ctx context.Context, directory *roomDirectory,
	request HostPlacementRequest, expected ...*Rooms) {
	t.Helper()
	hosts, err := directory.allocationHosts(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(hosts))
	for _, host := range hosts {
		got = append(got, host.ID)
	}
	want := make([]string, 0, len(expected))
	for _, host := range expected {
		want = append(want, host.node.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("eligible hosts for %+v: got %v, want %v", request, got, want)
	}
}

func TestPostgresRoomPlacementFencesIncompatibleRelease(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{})
	current, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	entry, _ := placementTestHost(t, ctx, store, key, HostClusterOptions{
		ModeFingerprints: map[string]string{mode.Key: current},
	}, 3, 8, mode)
	worker, _ := placementTestHost(t, ctx, peer, key, HostClusterOptions{
		Placement:        HostPlacementConfig{Region: "east"},
		ModeFingerprints: map[string]string{mode.Key: current},
	}, 3, 8, mode)
	stale, _ := placementTestHost(t, ctx, peer, key, HostClusterOptions{
		Placement:        HostPlacementConfig{Region: "west"},
		ModeFingerprints: map[string]string{mode.Key: other},
	}, 3, 8, mode)
	requirePlacementHosts(t, ctx, entry.directory, HostPlacementRequest{Mode: mode.Key, PreferredRegion: "east"}, worker, entry)
	hosts, err := entry.directory.placementStatuses(ctx, "")
	if err != nil || !slices.ContainsFunc(hosts, func(host hostPlacementStatus) bool {
		return host.Node.ID == stale.node.ID && host.ModeFingerprints[mode.Key] == other
	}) {
		t.Fatalf("operator placement view lost the incompatible release: %+v, %v", hosts, err)
	}
	player := roomTestSession(t, ctx, store, Player, "game")
	input := roomdirectory.CreateRoom{Name: "Release fence fixture", Mode: mode.Key}
	if _, err := entry.directory.createOnHost(ctx, stale.node, remoteRoomAllocation{
		Owner: player.ID, Request: input, RequestID: rand.Text(), ModeFingerprint: current,
	}); !errors.Is(err, netcode.ErrRoomLocked) {
		t.Fatalf("incompatible worker accepted a late allocation: %v", err)
	}
	room, err := entry.allocateRoom(ctx, player.ID, input, rand.Text(), false, "", "east", 0)
	if err != nil || room.Node.ID != worker.node.ID {
		t.Fatalf("compatible worker did not allocate: %+v, %v", room, err)
	}
}

func TestPostgresHostPlacementAdvertisesRanksAndFilters(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{})
	child := useMatchPolicy(rand.Text(), MatchPolicy{})
	child.Name, child.Parent = "Linked child", mode.Key
	unrelated := useMatchPolicy(rand.Text(), MatchPolicy{})
	east := HostClusterOptions{Placement: HostPlacementConfig{Region: "east"}}
	west := HostClusterOptions{Placement: HostPlacementConfig{Region: "west"}}
	entry, _ := placementTestHost(t, ctx, store, key, east, 2, 4, mode)
	target, _ := placementTestHost(t, ctx, store, key, west, 4, 8, mode, child)
	unsupported, _ := placementTestHost(t, ctx, store, key, west, 4, 8, unrelated)
	draining, _ := placementTestHost(t, ctx, store, key, west, 4, 8, mode)
	expired, _ := placementTestHost(t, ctx, store, key, west, 4, 8, mode)
	if err := draining.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second'
		WHERE id = $1`, expired.node.ID); err != nil {
		t.Fatal(err)
	}

	var region, modes string
	var maxRooms, maxConnections, connections int
	var overloaded bool
	err := store.db.QueryRowContext(ctx, `SELECT region, to_json(mode_keys), max_rooms, max_connections, connections, load_high
		FROM room_hosts WHERE id = $1`, target.node.ID).Scan(&region, &modes, &maxRooms, &maxConnections, &connections, &overloaded)
	var advertised []string
	if err != nil || json.Unmarshal([]byte(modes), &advertised) != nil || region != "west" ||
		!slices.Equal(advertised, []string{mode.Key}) || maxRooms != 4 || maxConnections != 8 || connections != 0 || overloaded {
		t.Fatalf("startup lease did not advertise root mode, region and capacity: %q %q %d %d %d %v, %v",
			region, modes, maxRooms, maxConnections, connections, overloaded, err)
	}
	requirePlacementHosts(t, ctx, entry.directory, HostPlacementRequest{Mode: mode.Key}, entry, target)
	requirePlacementHosts(t, ctx, entry.directory, HostPlacementRequest{Mode: child.Key})
	requirePlacementHosts(t, ctx, entry.directory, HostPlacementRequest{Mode: unrelated.Key}, unsupported)

	player := roomTestSession(t, ctx, store, Player, "game")
	create := roomdirectory.CreateRoom{Name: "Capacity fixture", Mode: mode.Key}
	for _, host := range []*Rooms{entry, target} {
		if _, err := host.create(ctx, player.ID, create, rand.Text(), false); err != nil {
			t.Fatal(err)
		}
	}
	request := HostPlacementRequest{Mode: mode.Key, PreferredRegion: "unknown"}
	requirePlacementHosts(t, ctx, entry.directory, request, target, entry)
	request.PreferredRegion = "east"
	requirePlacementHosts(t, ctx, entry.directory, request, entry, target)
	if _, err := entry.create(ctx, player.ID, create, rand.Text(), false); err != nil {
		t.Fatal(err)
	}
	requirePlacementHosts(t, ctx, entry.directory, request, target)
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET connections = max_connections WHERE id = $1`, target.node.ID); err != nil {
		t.Fatal(err)
	}
	requirePlacementHosts(t, ctx, entry.directory, request)
}

func TestPostgresHostPlacementRenewalEnforcesResourceLimits(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{})
	calls := make(chan []HostCandidate, 4)
	options := HostClusterOptions{SelectHost: func(_ context.Context, request HostPlacementRequest, candidates []HostCandidate) ([]string, error) {
		if request.Mode != mode.Key {
			return nil, ErrInvalid
		}
		calls <- candidates
		result := make([]string, 0, len(candidates))
		for _, candidate := range candidates {
			if candidate.Region == "west" {
				return []string{candidate.Node.ID}, nil
			}
			result = append(result, candidate.Node.ID)
		}
		return result, nil
	}}
	entry, _ := placementTestHost(t, ctx, store, key, options, 4, 8, mode)
	worker, _ := placementTestHost(t, ctx, store, key, HostClusterOptions{Placement: HostPlacementConfig{
		Region: "west", MaxCPUPercent: 80, MaxMemoryPercent: 75,
	}}, 5, 10, mode)
	player := roomTestSession(t, ctx, store, Player, "game")

	setLoad := func(cpu float64, available uint64) {
		t.Helper()
		worker.directory.snapshot = func() hoststats.Snapshot {
			return hoststats.Snapshot{System: hoststats.System{
				CPUPercent: &cpu, Memory: &hoststats.Memory{TotalBytes: 100, AvailableBytes: available},
			}}
		}
		if err := worker.directory.renew(ctx); err != nil {
			t.Fatal(err)
		}
	}
	request := HostPlacementRequest{Mode: mode.Key, PreferredRegion: "west"}
	fresh := remoteRoomAllocation{Owner: player.ID, RequestID: rand.Text(),
		Request: roomdirectory.CreateRoom{Name: "Resource fixture", Mode: mode.Key}}
	for _, load := range []struct {
		cpu       float64
		available uint64
	}{{cpu: 80, available: 90}, {cpu: 12, available: 25}} {
		setLoad(load.cpu, load.available)
		requirePlacementHosts(t, ctx, entry.directory, request, entry)
		if candidates := <-calls; len(candidates) != 1 || candidates[0].Node.ID != entry.node.ID {
			t.Fatalf("unavailable worker leaked into the configurable policy: %+v", candidates)
		}
		if _, err := hostCall[roomdirectory.RoomView](ctx, entry.directory, worker.node, http.MethodPost, "/internal/v1/rooms", fresh); !errors.Is(err, netcode.ErrRoomLocked) && !errors.Is(err, netcode.ErrRoomBusy) {
			t.Fatalf("authenticated allocation bypassed the destination resource gate: %v", err)
		}
	}

	setLoad(22, 50)
	room, err := entry.Create(ctx, player.ID, fresh.Request, fresh.RequestID)
	if err != nil || room.Node.ID != worker.node.ID {
		t.Fatalf("custom policy did not route to the recovered worker: %+v %v", room, err)
	}
	candidates := <-calls
	index := slices.IndexFunc(candidates, func(candidate HostCandidate) bool { return candidate.Node.ID == worker.node.ID })
	if index < 0 {
		t.Fatal("recovered worker was missing")
	}
	candidate := candidates[index]
	if candidate.Region != "west" || candidate.RoomLimit != 5 || candidate.ConnectionLimit != 10 || candidate.Rooms != 0 ||
		candidate.Connections != 0 || candidate.CPUPercent == nil || *candidate.CPUPercent != 22 ||
		candidate.MemoryPercent == nil || *candidate.MemoryPercent != 50 {
		t.Fatalf("unexpected recovered candidate: %+v", candidate)
	}
	setLoad(98, 90)
	retried, err := hostCall[roomdirectory.RoomView](ctx, entry.directory, worker.node, http.MethodPost, "/internal/v1/rooms", fresh)
	if err != nil || retried.ID != room.ID {
		t.Fatalf("an overload changed an already allocated idempotent request: %+v vs %+v, %v", room, retried, err)
	}
}

func TestPostgresHostPlacementUsesMatchmakingRegion(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{})
	_, entry := placementTestHost(t, ctx, store, key, HostClusterOptions{Placement: HostPlacementConfig{Region: "east"}}, 8, 8, mode)
	worker, _ := placementTestHost(t, ctx, store, key, HostClusterOptions{Placement: HostPlacementConfig{Region: "west"}}, 4, 8, mode)
	first, firstCharacter := roomTestPlayer(t, ctx, store)
	second, secondCharacter := roomTestPlayer(t, ctx, store)

	pending := submitMatchPolicy(t, ctx, entry, first, matchmaking.Request{Mode: mode.Key, CharacterID: firstCharacter.ID, Region: "west"})
	if pending.State != "queued" {
		t.Fatalf("first player was not queued: %+v", pending)
	}
	found := submitMatchPolicy(t, ctx, entry, second, matchmaking.Request{Mode: mode.Key, CharacterID: secondCharacter.ID, Region: "west"})
	if found.State != "matched" || found.Grant == nil || found.Grant.Room.Node.ID != worker.node.ID {
		t.Fatalf("match did not place the new room in the players' requested region: %+v", found)
	}
	var firstStatus matchmaking.Status
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/matchmaking/current", first.AccessToken, "", http.StatusOK, &firstStatus)
	if firstStatus.Grant == nil || firstStatus.Grant.Room.ID != found.Grant.Room.ID {
		t.Fatalf("players were not sent to the same preferred host room: %+v vs %+v", firstStatus, found)
	}
}

func TestPostgresHostPlacementOperatorPauseAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy(rand.Text(), MatchPolicy{})
	entryRooms, entry := placementTestHost(t, ctx, store, key, HostClusterOptions{}, 8, 8, mode)
	workerRooms, worker := placementTestHost(t, ctx, store, key, HostClusterOptions{Placement: HostPlacementConfig{Region: "west"}}, 8, 8, mode)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	reader := roomTestSession(t, ctx, store, Operator, "operator")
	player, character := roomTestPlayer(t, ctx, store)

	template := staff.Template{Key: rand.Text(), Name: "Read host placement", Permissions: []string{"metrics.read"}}
	body, err := json.Marshal(template)
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/admin/acl/templates", admin.AccessToken, string(body), http.StatusCreated, nil)
	roomTestRequest(t, ctx, worker, http.MethodPatch, "/v1/admin/accounts/"+reader.ID+"/access", admin.AccessToken,
		`{"previous":"","template":"`+template.Key+`"}`, http.StatusNoContent, nil)

	active, err := workerRooms.create(ctx, player.ID, roomdirectory.CreateRoom{Name: "Room retains admission", Mode: mode.Key}, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	const root = "/v1/admin/host/placement"
	target := root + "/" + workerRooms.node.ID
	roomTestRequest(t, ctx, entry, http.MethodGet, root, player.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodPut, target, reader.AccessToken, `{"paused":true}`, http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodPut, target, operator.AccessToken, `{}`, http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, entry, http.MethodPut, target, operator.AccessToken, `{"paused":true}`, http.StatusNoContent, nil)
	roomTestRequest(t, ctx, worker, http.MethodPut, target, operator.AccessToken, `{"paused":true}`, http.StatusNoContent, nil)
	if err := workerRooms.directory.renew(ctx); err != nil {
		t.Fatal(err)
	}
	request := HostPlacementRequest{Mode: mode.Key, PreferredRegion: "west"}
	requirePlacementHosts(t, ctx, entryRooms.directory, request, entryRooms)

	var report struct {
		Cluster bool
		Hosts   []hostPlacementStatus
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, root, reader.AccessToken, "", http.StatusOK, &report)
	index := slices.IndexFunc(report.Hosts, func(host hostPlacementStatus) bool { return host.Node.ID == workerRooms.node.ID })
	if !report.Cluster || index < 0 || !report.Hosts[index].Paused || report.Hosts[index].Draining || report.Hosts[index].Rooms != 1 {
		t.Fatalf("paused worker did not appear consistently on another HTTP host after renewal: %+v", report)
	}
	var grant admission.Grant
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/"+active.ID+"/reservations", player.AccessToken,
		`{"character_id":"`+character.ID+`"}`, http.StatusCreated, &grant)
	if grant.Room.ID != active.ID || grant.Ticket == "" {
		t.Fatalf("pausing new allocations disabled admission to an existing room: %+v", grant)
	}
	roomTestRequest(t, ctx, entry, http.MethodPut, target, operator.AccessToken, `{"paused":false}`, http.StatusNoContent, nil)
	requirePlacementHosts(t, ctx, entryRooms.directory, request, workerRooms, entryRooms)
	var pauses, resumes int
	err = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE details->>'paused' = 'true'),
		COUNT(*) FILTER (WHERE details->>'paused' = 'false') FROM audit_log
		WHERE actor_id = $1 AND action = 'set_host_placement_pause' AND target = $2 AND outcome = 'success'`,
		operator.ID, workerRooms.node.ID).Scan(&pauses, &resumes)
	if err != nil || pauses != 1 || resumes != 1 {
		t.Fatalf("unexpected completed audit records after repeat pause and resume: %d pauses, %d resumes, %v", pauses, resumes, err)
	}
}
