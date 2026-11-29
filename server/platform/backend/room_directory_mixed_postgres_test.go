package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory/rediscache"
)

type mixedDirectoryGroup struct {
	viewer Session
	room   roomdirectory.RoomView
	query  roomdirectory.SearchQuery
	entry  *httptest.Server
	stream *bufio.Reader
}

type mixedDirectoryPlayer struct {
	session   Session
	character Character
}

func TestPostgresRoomDirectoryMixedLoad(t *testing.T) {
	testRoomDirectoryMixedLoad(t, [2]HostClusterOptions{})
}

func TestPostgresRoomDirectoryMixedLoadWithRedis(t *testing.T) {
	address := os.Getenv("ASTRA_TEST_REDIS_URL")
	if address == "" {
		t.Skip("run the PostgreSQL fixture with --redis to compare the public room cache under load")
	}
	var options [2]HostClusterOptions
	for i := range options {
		cache, err := rediscache.NewRedisPublicRoomCache(address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cache.Close() })
		options[i].PublicDirectoryCache = cache
	}
	testRoomDirectoryMixedLoad(t, options)
}

func testRoomDirectoryMixedLoad(t *testing.T, observers [2]HostClusterOptions) {
	t.Helper()
	store, peer, authority := testPostgresStore(t), testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	const (
		groupCount    = 16
		waves         = 12
		joinsPerWave  = 3
		roomsPerGroup = 32
		pageSize      = 24
	)
	groups := make([]mixedDirectoryGroup, groupCount)
	for i := range groups {
		groups[i].viewer = roomTestSession(t, ctx, store, Player, "game")
	}
	players := make([]mixedDirectoryPlayer, waves*joinsPerWave)
	for i := range players {
		players[i].session, players[i].character = roomTestPlayer(t, ctx, store)
	}
	operator := roomTestSession(t, ctx, store, Admin, "operator")
	mode := useMatchPolicy("mixed-"+strings.ToLower(rand.Text()), MatchPolicy{})
	mode.Options.Config.MaxPlayers = len(players)
	mode.PreferFilledRooms = true
	key := rand.Text() + rand.Text()
	first, entry := placementTestHost(t, ctx, store, key, observers[0], 64, 128, mode)
	second, alternate := placementTestHost(t, ctx, peer, key, observers[1], 64, 128, mode)
	owner, worker := placementTestHost(t, ctx, authority, key, HostClusterOptions{}, 1024, 128, mode)
	for _, server := range []*httptest.Server{entry, alternate} {
		api := server.Config.Handler.(*API)
		go api.RunLive(ctx)
	}
	create := func(viewer Session, name, phase string, hidden bool) roomdirectory.RoomView {
		t.Helper()
		view, err := owner.create(ctx, viewer.ID, roomdirectory.CreateRoom{
			Name: name, Mode: mode.Key, Labels: map[string]string{"phase": phase}, Unlisted: hidden,
		}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	for i := range groups {
		group := &groups[i]
		phase := fmt.Sprintf("group-%02d", i)
		group.room = create(group.viewer, "Anchor", phase, false)
		group.query = roomdirectory.SearchQuery{Mode: mode.Key, Labels: group.room.Labels, Sort: "name", Limit: pageSize}
		group.entry = entry
		if i%2 == 0 {
			group.entry = alternate
		}
	}
	hidden := create(groups[0].viewer, "Hidden", groups[0].query.Labels["phase"], true)
	joinRoom := create(groups[0].viewer, "Ticket target", "joining", false)
	if _, err := authority.db.ExecContext(ctx, `INSERT INTO hosted_rooms (id, host_id, owner_id, mode_key, unlisted, snapshot)
		SELECT r.id || '-' || lpad(n::text, 2, '0'), r.host_id, r.owner_id, r.mode_key, FALSE, r.snapshot ||
			jsonb_build_object('id', r.id || '-' || lpad(n::text, 2, '0'), 'name', 'Background ' || lpad(n::text, 2, '0'))
		FROM hosted_rooms r CROSS JOIN generate_series(1, $3::int) n
		WHERE r.host_id = $1 AND r.mode_key = $2 AND r.snapshot->>'name' = 'Anchor'`, owner.node.ID, mode.Key, roomsPerGroup-1); err != nil {
		t.Fatal(err)
	}
	streams := slices.Clone(groups)
	for i := 0; i < len(groups); i += 4 {
		mirror := groups[i]
		mirror.entry = entry
		streams = append(streams, mirror)
	}
	for i := range streams {
		group := &streams[i]
		group.stream = openMixedDirectoryStream(t, ctx, group.entry, group.viewer, group.query)
		kind, baseline, err := readMixedDirectoryEvent(group.stream)
		if err != nil || kind != "rooms_snapshot" || !group.hasPage(baseline.Rooms, true) {
			t.Fatalf("group %d received an invalid baseline: %s %v %v", i, kind, directoryScaleIDs(baseline.Rooms), err)
		}
	}

	var browseSamples, visibilitySamples, joinSamples, retrySamples []time.Duration
	for wave := range waves {
		for _, host := range []*Rooms{first, second, owner} {
			if err := host.directory.renew(ctx); err != nil {
				t.Fatal(err)
			}
		}
		changes := make(map[string]roomdirectory.Occupancy, len(groups)+1)
		for _, group := range groups {
			occupancy := roomdirectory.RoomOccupancy(group.room)
			occupancy.Connected = wave%2 + 1
			changes[group.room.ID] = occupancy
		}
		private := roomdirectory.RoomOccupancy(hidden)
		private.Connected = wave%2 + 1
		changes[hidden.ID] = private

		type readResult struct {
			duration time.Duration
			err      error
		}
		type joinResult struct {
			first, retry time.Duration
			err          error
		}
		start := make(chan struct{})
		browse := make(chan readResult, len(groups))
		visible := make(chan readResult, len(streams))
		joined := make(chan joinResult, joinsPerWave)
		started := time.Now()
		for _, group := range groups {
			go func() {
				<-start
				begin := time.Now()
				rows, err := searchDirectoryScaleHTTP(ctx, group.entry, group.viewer, directoryScalePath(group.query)+"&public_only=true")
				if err == nil && !group.hasPage(rows, true) {
					err = fmt.Errorf("public browse changed its ID order or scope: %v", directoryScaleIDs(rows))
				}
				browse <- readResult{time.Since(begin), err}
			}()
		}
		for _, group := range streams {
			go func() {
				<-start
				err := group.observeOccupancy(changes[group.room.ID].Connected)
				visible <- readResult{time.Since(started), err}
			}()
		}
		for i := range joinsPerWave {
			go func() {
				<-start
				player := players[wave*joinsPerWave+i]
				endpoint := "/v1/rooms/join"
				if i%2 != 0 {
					endpoint = "/v1/rooms/join-or-create"
				}
				firstTime, retry, err := mixedDirectoryReserve(ctx, entry, alternate, endpoint, player, joinRoom)
				joined <- joinResult{firstTime, retry, err}
			}()
		}
		close(start)
		if err := roomdirectory.PatchOccupancy(ctx, authority.db, owner.node.ID, owner.directory.incarnation, changes); err != nil {
			t.Fatal(err)
		}
		for range len(groups) {
			read := <-browse
			if read.err != nil {
				t.Fatal(read.err)
			}
			browseSamples = append(browseSamples, read.duration)
		}
		for range len(streams) {
			update := <-visible
			if update.err != nil {
				t.Fatal(update.err)
			}
			visibilitySamples = append(visibilitySamples, update.duration)
		}
		for range joinsPerWave {
			grant := <-joined
			if grant.err != nil {
				t.Fatal(grant.err)
			}
			joinSamples = append(joinSamples, grant.first)
			retrySamples = append(retrySamples, grant.retry)
		}
	}

	for _, player := range players {
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM hosted_seats WHERE character_id = $1 AND room_id = $2`,
			player.character.ID, joinRoom.ID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("expected one durable seat on the target room, got %d: %v", count, err)
		}
	}
	entryMetrics := metricsFixtureGet(t, ctx, entry, "/metrics", operator.AccessToken, http.StatusOK)
	assertMetricText(t, entryMetrics,
		roomPhaseMetric+`_count{phase="candidate_query",outcome="ok"} `,
		roomPhaseMetric+`_count{phase="remote_candidate",outcome="ok"} `,
		roomPhaseMetric+`_count{phase="lobby_read",outcome="ok"} `,
		roomPhaseMetric+`_count{phase="lobby_projection",outcome="changed"} `,
		roomJoinMetric+`_count{operation="join",outcome="ok"} `,
		roomJoinMetric+`_count{operation="join_or_create",outcome="ok"} `,
		fmt.Sprintf("%s_sum %d\n", roomProbeMetric, len(players)),
		fmt.Sprintf("%s_count %d\n", roomProbeMetric, len(players)))
	workerMetrics := metricsFixtureGet(t, ctx, worker, "/metrics", operator.AccessToken, http.StatusOK)
	assertMetricText(t, workerMetrics,
		roomPhaseMetric+`_count{phase="seat_claim",outcome="ok"} `,
		roomPhaseMetric+`_count{phase="seat_ticket",outcome="ok"} `,
		roomPhaseMetric+`_count{phase="seat_issue",outcome="ok"} `)
	cacheEnabled := observers[0].PublicDirectoryCache != nil
	lobbyQueries := entry.Config.Handler.(*API).live.lobbyQueries.Load() + alternate.Config.Handler.(*API).live.lobbyQueries.Load()
	t.Logf("redis_public_cache=%t lobby_postgres_queries=%d", cacheEnabled, lobbyQueries)
	if cacheEnabled {
		assertMetricText(t, entryMetrics, `# TYPE astra_public_room_directory_cache_reads_total counter`)
		entryCache := &first.directory.publicCacheMetrics
		alternateCache := &second.directory.publicCacheMetrics
		hits := entryCache.hits.Load() + alternateCache.hits.Load()
		misses := entryCache.misses.Load() + alternateCache.misses.Load()
		unavailable := entryCache.unavailable.Load() + alternateCache.unavailable.Load()
		t.Logf("redis_public_cache_hits=%d misses=%d unavailable=%d", hits, misses, unavailable)
		if hits == 0 {
			t.Fatal("the mixed directory workload never reused a public room page")
		}
	}

	unlisted := true
	if _, err := owner.UpdateListing(ctx, groups[0].room.ID, groups[0].viewer.ID, false, roomdirectory.RoomListingUpdate{Unlisted: &unlisted}); err != nil {
		t.Fatal(err)
	}
	if err := streams[0].observeRemoval(); err != nil {
		t.Fatal(err)
	}
	resumed := openMixedDirectoryStream(t, ctx, entry, groups[0].viewer, groups[0].query)
	kind, baseline, err := readMixedDirectoryEvent(resumed)
	if err != nil || kind != "rooms_snapshot" || !groups[0].hasPage(baseline.Rooms, false) {
		t.Fatalf("resuming across entry hosts did not rebuild the public list: %s %v %v", kind, directoryScaleIDs(baseline.Rooms), err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, owner.node.ID); err != nil {
		t.Fatal(err)
	}
	for {
		kind, update, err := readMixedDirectoryEvent(resumed)
		if err != nil {
			t.Fatalf("public SSE did not reconcile a silently expired lease: %v", err)
		}
		if kind == "rooms_snapshot" && len(update.Rooms) == 0 ||
			kind == "rooms_patch" && len(update.Order) == 0 && len(update.Upsert) == 0 && len(update.Remove) == pageSize {
			break
		}
	}
	t.Logf("hosts=3 same_mode_filters=%d sse_streams=%d public_rows=%d occupancy_waves=%d unique_remote_tickets=%d probes_per_first_join=1",
		len(groups), len(streams), len(groups)*roomsPerGroup+1, waves, len(players))
	logDirectoryScaleLatency(t, "mixed_browse_http", browseSamples)
	logDirectoryScaleLatency(t, "mixed_occupancy_write_to_sse", visibilitySamples)
	logDirectoryScaleLatency(t, "mixed_remote_join_http", joinSamples)
	logDirectoryScaleLatency(t, "mixed_idempotent_join_http", retrySamples)
}

func (group mixedDirectoryGroup) hasPage(rooms []roomdirectory.RoomView, includeAnchor bool) bool {
	if len(rooms) != group.query.Limit {
		return false
	}
	for i, room := range rooms {
		want := group.room.ID
		if i != 0 || !includeAnchor {
			offset := i
			if !includeAnchor {
				offset++
			}
			want += fmt.Sprintf("-%02d", offset)
		}
		if room.ID != want || room.Unlisted || room.Mode != group.query.Mode || !roomdirectory.MatchesLabels(room.Labels, group.query.Labels) {
			return false
		}
	}
	return true
}

func (group mixedDirectoryGroup) observeOccupancy(connected int) error {
	kind, update, err := readMixedDirectoryEvent(group.stream)
	if err != nil {
		return fmt.Errorf("watch group %s: %w", group.query.Labels["phase"], err)
	}
	if kind == "rooms_snapshot" && group.hasPage(update.Rooms, true) && update.Rooms[0].Connected == connected ||
		kind == "rooms_patch" && len(update.Upsert) == 1 && len(update.Remove) == 0 &&
			update.Upsert[0].ID == group.room.ID && !update.Upsert[0].Unlisted && update.Upsert[0].Connected == connected {
		return nil
	}
	return fmt.Errorf("group %s got an out-of-scope or incomplete %s", group.query.Labels["phase"], kind)
}

func (group mixedDirectoryGroup) observeRemoval() error {
	kind, update, err := readMixedDirectoryEvent(group.stream)
	if err != nil {
		return err
	}
	if kind == "rooms_snapshot" && group.hasPage(update.Rooms, false) ||
		kind == "rooms_patch" && slices.Equal(update.Remove, []string{group.room.ID}) && !slices.Contains(update.Order, group.room.ID) {
		return nil
	}
	return fmt.Errorf("unlisting did not remove the anchor from the public stream: %s", kind)
}

func openMixedDirectoryStream(t *testing.T, ctx context.Context, entry *httptest.Server, viewer Session, query roomdirectory.SearchQuery) *bufio.Reader {
	t.Helper()
	path := strings.Replace(directoryScalePath(query), "/v1/rooms?", "/v1/rooms/live?", 1)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, entry.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+viewer.AccessToken)
	request.Header.Set("Last-Event-ID", "99")
	response, err := entry.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("room stream got status %d, content type %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	return bufio.NewReader(response.Body)
}

func readMixedDirectoryEvent(stream *bufio.Reader) (string, roomLobbyTestEvent, error) {
	var kind string
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			return "", roomLobbyTestEvent{}, err
		}
		line = strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(line, "event: "); ok {
			kind = value
		}
		if value, ok := strings.CutPrefix(line, "data: "); ok {
			var event roomLobbyTestEvent
			err := json.Unmarshal([]byte(value), &event)
			return kind, event, err
		}
	}
}

func mixedDirectoryReserve(ctx context.Context, entry, alternate *httptest.Server, path string, player mixedDirectoryPlayer, room roomdirectory.RoomView) (time.Duration, time.Duration, error) {
	input := map[string]any{"mode": room.Mode, "labels": room.Labels, "character_id": player.character.ID}
	if path == "/v1/rooms/join-or-create" {
		input["name"] = room.Name
	}
	body, err := json.Marshal(input)
	if err != nil {
		return 0, 0, err
	}
	reserve := func(server *httptest.Server) (admission.Grant, time.Duration, error) {
		start := time.Now()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, strings.NewReader(string(body)))
		if err != nil {
			return admission.Grant{}, 0, err
		}
		request.Header.Set("Authorization", "Bearer "+player.session.AccessToken)
		request.Header.Set("Content-Type", "application/json")
		response, err := server.Client().Do(request)
		if err != nil {
			return admission.Grant{}, 0, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusCreated {
			return admission.Grant{}, 0, fmt.Errorf("%s returned status %d", path, response.StatusCode)
		}
		var grant admission.Grant
		err = json.NewDecoder(response.Body).Decode(&grant)
		return grant, time.Since(start), err
	}
	first, firstTime, err := reserve(entry)
	if err != nil {
		return 0, 0, err
	}
	if first.Room.ID != room.ID || first.Room.Node.ID != room.Node.ID || first.Character != player.character.ID || first.Ticket == "" {
		return 0, 0, fmt.Errorf("%s issued the ticket for a different room, host, or character", path)
	}
	second, retryTime, err := reserve(alternate)
	if err != nil {
		return 0, 0, err
	}
	if second.Room.ID != first.Room.ID || second.Ticket != first.Ticket || !second.ExpiresAt.Equal(first.ExpiresAt) {
		return 0, 0, fmt.Errorf("%s changed the reservation when replayed on another host", path)
	}
	return firstTime, retryTime, nil
}
