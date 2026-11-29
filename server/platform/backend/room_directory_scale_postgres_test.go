package backend

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresRoomDirectoryScale(t *testing.T) {
	for _, count := range []int{1000, 10000} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			store := testPostgresStore(t)
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			first, _, entry := roomTestHosts(t, ctx, store)
			owner := roomTestSession(t, ctx, store, Player, "game")
			peer := roomTestSession(t, ctx, store, Player, "game")
			fixture := seedDirectoryScale(t, ctx, store, count, owner.ID, peer.ID)

			cases := []struct {
				name   string
				viewer Session
				query  roomdirectory.SearchQuery
			}{
				{"public-id", Session{}, roomdirectory.SearchQuery{Mode: fixture.mode, Limit: 31}},
				{"owner-default", owner, roomdirectory.SearchQuery{Mode: fixture.mode, Limit: 256}},
				{"name-deep", owner, roomdirectory.SearchQuery{Mode: fixture.mode, Sort: "name", Limit: 37, Offset: count / 3}},
				{"fullest", peer, roomdirectory.SearchQuery{Mode: fixture.mode, Sort: "fullest", Limit: 41}},
				{"emptiest-open", owner, roomdirectory.SearchQuery{Mode: fixture.mode, Sort: "emptiest", Limit: 41, MinSeats: 3}},
				{"common-label", owner, roomdirectory.SearchQuery{Mode: fixture.mode, Sort: "name", Labels: map[string]string{"phase": "waiting"}, Limit: 37}},
				{"rare-labels-open", owner, roomdirectory.SearchQuery{Mode: fixture.mode, Sort: "emptiest", Labels: map[string]string{"phase": "rare", "zone": "east"}, Limit: 29, MinSeats: 2}},
				{"child-hidden", peer, roomdirectory.SearchQuery{Mode: fixture.mode + "-cell", Sort: "name", Limit: 19}},
			}
			for _, scenario := range cases {
				t.Run(scenario.name, func(t *testing.T) {
					query, viewer := scenario.query, scenario.viewer
					expected := fixture.page(viewer.ID, query)
					if scenario.name != "child-hidden" && len(expected) == 0 {
						t.Fatal("fixture has no results for this scenario")
					}
					assertDirectoryScalePage(t, ctx, first.directory, entry, viewer, query, expected)
					explainDirectoryScale(t, ctx, store, viewer.ID, query)
					measureDirectoryScale(t, ctx, first.directory, entry, viewer, query, expected)
				})
			}

			// Tied name and occupancy groups deliberately span page boundaries.
			for _, sort := range []string{"name", "fullest", "emptiest"} {
				for _, viewer := range []Session{owner, peer} {
					query := roomdirectory.SearchQuery{Mode: fixture.mode, Sort: sort, Limit: 13}
					for page := 0; page < 4; page++ {
						query.Offset = page * query.Limit
						assertDirectoryScalePage(t, ctx, first.directory, entry, viewer, query, fixture.page(viewer.ID, query))
					}
				}
			}

			if count == 10000 {
				checkDirectoryScaleCursor(t, ctx, entry, owner, fixture)
				checkDirectoryScaleAdmission(t, ctx, store, owner, peer, fixture)
			}
		})
	}
}

type directoryScaleFixture struct {
	mode    string
	rooms   []roomdirectory.RoomView
	expired map[string]bool
}

func seedDirectoryScale(t *testing.T, ctx context.Context, store *Store, count int, owner, peer string) directoryScaleFixture {
	t.Helper()
	prefix := "ds" + strings.ToLower(rand.Text()[:8]) + "-"
	fixture := directoryScaleFixture{mode: prefix + "main", rooms: make([]roomdirectory.RoomView, count), expired: make(map[string]bool)}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		for _, query := range []string{
			`DELETE FROM room_hosts WHERE left(id, length($1::text)) = $1`,
			`DELETE FROM accounts WHERE left(id, length($1::text)) = $1`,
		} {
			if _, err := store.db.ExecContext(cleanup, query, prefix); err != nil {
				t.Errorf("remove scale fixture: %v", err)
			}
		}
	})
	nodes := make([]roomdirectory.Node, (count+49)/50)
	for index := range nodes {
		node := roomdirectory.Node{ID: fmt.Sprintf("%sh%03d", prefix, index), Role: roomdirectory.NodeCombined,
			API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000", DirectIP: true}
		nodes[index] = node
		fixture.expired[node.ID] = index%5 == 2
	}
	names := []string{"Court", "Court", "Gate", "Portal", "草原"}
	for index := range fixture.rooms {
		room := roomdirectory.RoomView{
			ID: fmt.Sprintf("%sr%05d", prefix, index), Owner: fmt.Sprintf("%sa%d", prefix, index/4),
			Node: nodes[index%len(nodes)], Capacity: 8, Accepting: index%13 != 6, ReservationSeconds: 10,
			CreateRoom: roomdirectory.CreateRoom{
				Mode: fixture.mode, Name: names[index%len(names)],
				Unlisted: index%7 == 1, Labels: map[string]string{"phase": "waiting", "zone": "east"},
			},
		}
		room.Connected, room.Reserved, room.Reconnecting = index%5, index/3%3, index/7%3
		if index%11 >= 9 {
			room.Mode = fixture.mode + "-side"
		}
		if index%19 == 4 {
			room.Mode, room.ParentRoom = fixture.mode+"-cell", fixture.rooms[index-1].ID
		}
		if index%17 >= 13 {
			room.Labels["phase"] = "playing"
		}
		if index%11 >= 5 {
			room.Labels["zone"] = "west"
		}
		if index%113 == 0 {
			room.Labels["phase"], room.Labels["zone"] = "rare", "east"
			room.Mode, room.ParentRoom = fixture.mode, ""
		}
		switch index {
		case 1:
			room.Owner, room.Unlisted = owner, true
		case 3:
			room.Owner, room.Unlisted = peer, true
		case 5:
			room.Connected, room.Reserved, room.Reconnecting = 5, 2, 1
		}
		fixture.rooms[index] = room
	}

	nodeRows, err := json.Marshal(nodes)
	if err != nil {
		t.Fatal(err)
	}
	snapshots, err := json.Marshal(fixture.rooms)
	if err != nil {
		t.Fatal(err)
	}
	expired := make([]string, 0, len(nodes)/5)
	for _, node := range nodes {
		if fixture.expired[node.ID] {
			expired = append(expired, node.ID)
		}
	}
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO accounts(id, email, display_name, password_hash)
			SELECT $1::text || 'a' || n, $1::text || 'a' || n || '@example.test', 'Scale fixture', ''::bytea
			FROM generate_series(0, $2::int - 1) AS n`, []any{prefix, (count + 3) / 4}},
		{`INSERT INTO room_hosts(id, incarnation, api_origin, udp_endpoint, direct_ip, mode_keys, lease_until)
			SELECT item->>'id', 'scale-fixture', item->>'api', item->>'udp', TRUE, $2::text[],
				CASE WHEN (item->>'id') = ANY($3::text[]) THEN statement_timestamp() - INTERVAL '1 hour'
					ELSE statement_timestamp() + INTERVAL '1 hour' END
			FROM jsonb_array_elements($1::jsonb) AS item`, []any{string(nodeRows), []string{fixture.mode, fixture.mode + "-side", fixture.mode + "-cell"}, expired}},
		{`INSERT INTO hosted_rooms(id, host_id, owner_id, mode_key, parent_room_id, unlisted, snapshot)
			SELECT snapshot->>'id', snapshot->'node'->>'id', snapshot->>'owner', snapshot->>'mode',
				snapshot->>'parent_room_id', (snapshot->>'unlisted')::boolean, snapshot
			FROM jsonb_array_elements($1::jsonb) AS snapshot`, []any{string(snapshots)}},
		{`ANALYZE room_hosts`, nil},
		{`ANALYZE hosted_rooms`, nil},
	} {
		if _, err := store.db.ExecContext(ctx, step.sql, step.args...); err != nil {
			t.Fatal(err)
		}
	}
	return fixture
}

func (fixture directoryScaleFixture) page(viewer string, query roomdirectory.SearchQuery) []string {
	var visible []roomdirectory.RoomView
	for _, room := range fixture.rooms {
		if fixture.expired[room.Node.ID] || room.ParentRoom != "" || (room.Unlisted && room.Owner != viewer) ||
			(query.Mode != "" && room.Mode != query.Mode) {
			continue
		}
		occupied := room.Connected + room.Reserved + room.Reconnecting
		if query.MinSeats > 0 && (!room.Accepting || room.Capacity-occupied < query.MinSeats) {
			continue
		}
		matches := true
		for label, expected := range query.Labels {
			if room.Labels[label] != expected {
				matches = false
				break
			}
		}
		if matches {
			visible = append(visible, room)
		}
	}
	slices.SortFunc(visible, func(a, b roomdirectory.RoomView) int {
		filledA, filledB := a.Connected+a.Reserved+a.Reconnecting, b.Connected+b.Reserved+b.Reconnecting
		switch query.Sort {
		case "name":
			return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
		case "fullest":
			return cmp.Or(cmp.Compare(filledB, filledA), cmp.Compare(a.ID, b.ID))
		case "emptiest":
			return cmp.Or(cmp.Compare(filledA, filledB), cmp.Compare(a.ID, b.ID))
		default:
			return cmp.Compare(a.ID, b.ID)
		}
	})
	start := min(query.Offset, len(visible))
	return directoryScaleIDs(visible[start:min(start+query.Limit, len(visible))])
}

func directoryScaleIDs(rooms []roomdirectory.RoomView) []string {
	ids := make([]string, len(rooms))
	for index, room := range rooms {
		ids[index] = room.ID
	}
	return ids
}

func directoryScalePath(query roomdirectory.SearchQuery) string {
	values := url.Values{"mode": {query.Mode}, "limit": {strconv.Itoa(query.Limit)}}
	if query.Sort != "" {
		values.Set("sort", query.Sort)
	}
	if query.MinSeats > 0 {
		values.Set("min_seats", strconv.Itoa(query.MinSeats))
	}
	if query.Offset > 0 {
		values.Set("offset", strconv.Itoa(query.Offset))
	}
	for key, value := range query.Labels {
		values.Set("label."+key, value)
	}
	return "/v1/rooms?" + values.Encode()
}

func searchDirectoryScaleHTTP(ctx context.Context, entry *httptest.Server, viewer Session, path string) ([]roomdirectory.RoomView, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, entry.URL+path, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+viewer.AccessToken)
	response, err := entry.Client().Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("directory HTTP status %d", response.StatusCode)
	}
	var results []roomdirectory.RoomView
	err = json.NewDecoder(response.Body).Decode(&results)
	return results, err
}

func assertDirectoryScalePage(t *testing.T, ctx context.Context, directory *roomDirectory, entry *httptest.Server, viewer Session, query roomdirectory.SearchQuery, expected []string) {
	t.Helper()
	results, err := directory.projection().Search(ctx, viewer.ID, query)
	if err != nil || !slices.Equal(directoryScaleIDs(results), expected) {
		t.Fatalf("SQL search %+v: got %v, want %v: %v", query, directoryScaleIDs(results), expected, err)
	}
	if viewer.ID == "" {
		return // The public-only SQL branch is internal. Player HTTP requires a session.
	}
	results, err = searchDirectoryScaleHTTP(ctx, entry, viewer, directoryScalePath(query))
	if err != nil || !slices.Equal(directoryScaleIDs(results), expected) {
		t.Fatalf("HTTP search %+v: got %v, want %v: %v", query, directoryScaleIDs(results), expected, err)
	}
}

type directoryScalePlanNode struct {
	NodeType          string                   `json:"Node Type"`
	Relation          string                   `json:"Relation Name"`
	Index             string                   `json:"Index Name"`
	Rows              int                      `json:"Actual Rows"`
	Loops             int                      `json:"Actual Loops"`
	RowsRemoved       int                      `json:"Rows Removed by Filter"`
	RowsRecheck       int                      `json:"Rows Removed by Index Recheck"`
	RowsRemovedByJoin int                      `json:"Rows Removed by Join Filter"`
	SharedHitBlocks   int                      `json:"Shared Hit Blocks"`
	SharedReadBlocks  int                      `json:"Shared Read Blocks"`
	Children          []directoryScalePlanNode `json:"Plans"`
}

func explainDirectoryScale(t *testing.T, ctx context.Context, store *Store, viewer string, query roomdirectory.SearchQuery) {
	t.Helper()
	statement, args := roomdirectory.SearchStatement(viewer, query)
	var data []byte
	if err := store.db.QueryRowContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+statement, args...).Scan(&data); err != nil {
		t.Fatal(err)
	}
	var plans []struct {
		Plan      directoryScalePlanNode
		Planning  float64 `json:"Planning Time"`
		Execution float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(data, &plans); err != nil || len(plans) != 1 || plans[0].Plan.NodeType == "" {
		t.Fatalf("could not read PostgreSQL plan: %v", err)
	}
	root := plans[0]
	t.Logf("explain planning_ms=%.3f execution_ms=%.3f result_rows=%d shared_hits=%d shared_reads=%d",
		root.Planning, root.Execution, root.Plan.Rows, root.Plan.SharedHitBlocks, root.Plan.SharedReadBlocks)
	var logPlan func(directoryScalePlanNode)
	logPlan = func(node directoryScalePlanNode) {
		if node.Relation != "" || node.Index != "" || node.RowsRemovedByJoin != 0 {
			t.Logf("plan_node=%q relation=%q index=%q rows_per_loop=%d loops=%d rows_filtered_per_loop=%d rows_rechecked_per_loop=%d rows_join_filtered_per_loop=%d",
				node.NodeType, node.Relation, node.Index, node.Rows, node.Loops, node.RowsRemoved, node.RowsRecheck, node.RowsRemovedByJoin)
		}
		for _, child := range node.Children {
			logPlan(child)
		}
	}
	logPlan(root.Plan)
	compact, err := json.Marshal(json.RawMessage(data))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("explain_json=%s", compact)
}

func measureDirectoryScale(t *testing.T, ctx context.Context, directory *roomDirectory, entry *httptest.Server, viewer Session, query roomdirectory.SearchQuery, expected []string) {
	t.Helper()
	measure := func(name string, search func() ([]roomdirectory.RoomView, error)) {
		var samples [100]time.Duration
		for index := range samples {
			start := time.Now()
			rows, err := search()
			samples[index] = time.Since(start)
			if err != nil || !slices.Equal(directoryScaleIDs(rows), expected) {
				t.Fatalf("%s sample %d diverged from expected page: %v", name, index, err)
			}
		}
		logDirectoryScaleLatency(t, name, samples[:])
	}
	measure("sql_and_decode", func() ([]roomdirectory.RoomView, error) { return directory.projection().Search(ctx, viewer.ID, query) })
	if viewer.ID != "" {
		path := directoryScalePath(query)
		measure("http_and_decode", func() ([]roomdirectory.RoomView, error) { return searchDirectoryScaleHTTP(ctx, entry, viewer, path) })
	}
}

func logDirectoryScaleLatency(t *testing.T, name string, samples []time.Duration) {
	t.Helper()
	slices.Sort(samples)
	percentile := func(p int) time.Duration { return samples[(p*len(samples)+99)/100-1].Round(time.Microsecond) }
	t.Logf("%s samples=%d p50=%s p95=%s p99=%s", name, len(samples), percentile(50), percentile(95), percentile(99))
}

func checkDirectoryScaleCursor(t *testing.T, ctx context.Context, entry *httptest.Server, owner Session, fixture directoryScaleFixture) {
	t.Helper()
	depth, limit := len(fixture.rooms)/3, 37
	query := roomdirectory.SearchQuery{Mode: fixture.mode, Sort: "name", Limit: limit, Offset: depth}
	want := fixture.page(owner.ID, query)
	path := "/v1/rooms/page?mode=" + url.QueryEscape(fixture.mode) + "&sort=name&limit="
	readPage := func(pageLimit int, after string) roomdirectory.RoomSearchPage {
		t.Helper()
		var page roomdirectory.RoomSearchPage
		roomTestRequest(t, ctx, entry, http.MethodGet, path+strconv.Itoa(pageLimit)+"&after="+url.QueryEscape(after), owner.AccessToken,
			"", http.StatusOK, &page)
		return page
	}
	after := ""
	for remaining := depth; remaining > 0; {
		step := min(remaining, 256)
		page := readPage(step, after)
		if len(page.Rooms) != step || page.Next == "" {
			t.Fatalf("cursor ended before deep-page sample at offset %d", depth-remaining)
		}
		after = page.Next
		remaining -= step
	}
	var samples [100]time.Duration
	for i := range samples {
		start := time.Now()
		page := readPage(limit, after)
		samples[i] = time.Since(start)
		if actual := directoryScaleIDs(page.Rooms); !slices.Equal(actual, want) {
			t.Fatalf("cursor sample %d at offset %d: got %v, want %v", i, depth, actual, want)
		}
	}
	logDirectoryScaleLatency(t, "name_deep_cursor_http_and_decode", samples[:])
}

func checkDirectoryScaleAdmission(t *testing.T, ctx context.Context, store *Store, owner, peer Session, fixture directoryScaleFixture) {
	t.Helper()
	_, remote, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	room, err := remote.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Scale admission", Mode: "listing"}, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, peer.ID, "Scale entrant", "fixture", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	query := roomdirectory.SearchQuery{Mode: fixture.mode, Sort: "name", Labels: map[string]string{"phase": "waiting"}, Limit: 37}
	path, expected := directoryScalePath(query), fixture.page(peer.ID, query)
	type readerResult struct {
		samples []time.Duration
		err     error
	}
	start := make(chan struct{})
	entered := make(chan struct{}, 6)
	results := make(chan readerResult, 6)
	for index := range cap(results) {
		host := entry
		if index%2 != 0 {
			host = worker
		}
		go func() {
			<-start
			entered <- struct{}{}
			var result readerResult
			for range 20 {
				begin := time.Now()
				rows, err := searchDirectoryScaleHTTP(ctx, host, peer, path)
				result.samples = append(result.samples, time.Since(begin))
				if err != nil || !slices.Equal(directoryScaleIDs(rows), expected) {
					result.err = fmt.Errorf("concurrent search returned a different page: %v", err)
					break
				}
			}
			results <- result
		}()
	}
	close(start)
	for range cap(entered) {
		<-entered
	}
	admitStart := time.Now()
	var grant admission.Grant
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/"+room.ID+"/reservations", peer.AccessToken,
		fmt.Sprintf(`{"character_id":%q}`, character.ID), http.StatusCreated, &grant)
	t.Logf("remote_reservation_under_read_load=%s", time.Since(admitStart).Round(time.Microsecond))
	var samples []time.Duration
	for range cap(results) {
		result := <-results
		if result.err != nil {
			t.Error(result.err)
		}
		samples = append(samples, result.samples...)
	}
	logDirectoryScaleLatency(t, "concurrent_http_and_decode", samples)
	if grant.Room.ID != room.ID || grant.Room.Node.ID != remote.node.ID || grant.Character != character.ID || grant.Ticket == "" {
		t.Fatal("reservation did not return the remote authoritative seat")
	}
	if held, err := remote.directory.seats().Contains(ctx, room.ID, character.ID); err != nil || !held {
		t.Fatalf("reservation did not commit its PostgreSQL seat: %v, %v", held, err)
	}
}

func TestPostgresJoinOrCreateWithDenseDirectory(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	coordinator, owner, entry := roomTestHosts(t, ctx, store)
	host, _ := roomTestPlayer(t, ctx, store)
	entrant, character := roomTestPlayer(t, ctx, store)
	labels := map[string]string{"phase": rand.Text()}
	room, err := owner.create(ctx, host.ID, roomdirectory.CreateRoom{Name: "Live admission", Mode: "listing", Labels: labels}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	// These rows model snapshots no longer backed by a local room. They are
	// deliberately earlier than the working room in the global listing.
	const decoys = 1024
	prefix := "0" + rand.Text() + "-"
	if _, err := store.db.ExecContext(ctx, `INSERT INTO hosted_rooms (id, host_id, owner_id, mode_key, unlisted, snapshot)
		SELECT decoy.id, r.host_id, r.owner_id, r.mode_key, FALSE, r.snapshot ||
			jsonb_build_object('id', decoy.id, 'capacity', 8, 'connected', 8, 'reserved', 0, 'reconnecting', 0)
		FROM hosted_rooms r CROSS JOIN generate_series(1, $3::integer) i
		CROSS JOIN LATERAL (SELECT $2 || lpad(i::text, 4, '0') AS id) decoy
		WHERE r.id = $1`, room.ID, prefix, decoys); err != nil {
		t.Fatal(err)
	}
	transport := coordinator.directory.client.Transport
	var probes atomic.Int32
	coordinator.directory.client.Transport = roomJoinRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodPost && (strings.HasSuffix(request.URL.Path, "/reservations") ||
			request.URL.Path == "/internal/v1/rooms/join-candidate") {
			probes.Add(1)
		}
		return transport.RoundTrip(request)
	})

	body, err := json.Marshal(struct {
		JoinRoomFilter
		Character string `json:"character_id"`
	}{JoinRoomFilter: JoinRoomFilter{Mode: room.Mode, Labels: labels}, Character: character.ID})
	if err != nil {
		t.Fatal(err)
	}
	var grant admission.Grant
	started := time.Now()
	defer func() {
		t.Logf("join_or_create_decoys=%d owner_requests=%d elapsed=%s", decoys, probes.Load(), time.Since(started).Round(time.Microsecond))
	}()
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/join-or-create", entrant.AccessToken, string(body), http.StatusCreated, &grant)
	if grant.Room.ID != room.ID || grant.Character != character.ID || grant.Ticket == "" || probes.Load() != 1 {
		t.Fatalf("expected one authoritative grant from a single owner request, got room=%q owner_requests=%d", grant.Room.ID, probes.Load())
	}
}
