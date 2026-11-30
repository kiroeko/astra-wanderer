//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package duel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"google.golang.org/protobuf/proto"
)

func TestPostgresHostedDuelFromEmptyDatabase(t *testing.T) {
	dsn, library := os.Getenv("ASTRA_DUEL_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || library == "" {
		t.Skip("run the PostgreSQL acceptance script with a native bridge")
	}
	ctx, stop := context.WithTimeout(t.Context(), 25*time.Second)
	t.Cleanup(stop)
	db, _, err := postgres.Open(ctx, dsn, postgres.DefaultPool())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_catalog.pg_tables WHERE schemaname = current_schema()`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("duel fixture must start empty: %d tables (%v)", tables, err)
	}
	for range 2 {
		if err := Migrate(ctx, dsn); err != nil {
			t.Fatal(err)
		}
	}
	var extra bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_catalog.pg_tables WHERE schemaname = current_schema()
		AND tablename IN ('farm_actions','wallets','audit_log','tournaments','guilds','parties'))`).Scan(&extra); err != nil || extra {
		t.Fatalf("duel installed an unused component: %v (%v)", extra, err)
	}
	config := Config{DatabaseDSN: dsn, NativeLibrary: library}
	if !t.Run("failed_publication_leaves_no_host", func(t *testing.T) {
		const reject = `ALTER TABLE room_hosts ADD CONSTRAINT reject_duel_registration CHECK (id <> 'duel')`
		if _, err := db.ExecContext(ctx, reject); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.ExecContext(ctx, `ALTER TABLE room_hosts DROP CONSTRAINT reject_duel_registration`); err != nil {
				t.Error(err)
			}
		}()
		start, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ready := false
		err := Serve(start, config, nil, func(Endpoints) {
			ready = true
			cancel()
		})
		if ready || postgres.SQLState(err) != "23514" {
			t.Fatalf("expected rejected host publication, ready=%t: %v", ready, err)
		}
		var present bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM room_hosts)`).Scan(&present); err != nil || present {
			t.Fatalf("failed publication left a host record: %t (%v)", present, err)
		}
	}) {
		return
	}
	sockets, err := gns.Load(library)
	if err != nil {
		t.Fatal(err)
	}
	ready, exited := make(chan Endpoints, 1), make(chan struct{})
	hostCtx, stopHost := context.WithCancel(ctx)
	var hostErr error
	go func() {
		defer close(exited)
		hostErr = Serve(hostCtx, config, nil, func(endpoint Endpoints) { ready <- endpoint })
	}()
	t.Cleanup(func() {
		stopHost()
		select {
		case <-exited:
			if hostErr != nil && !t.Failed() {
				t.Error(hostErr)
			}
		case <-time.After(6 * time.Second):
			t.Error("duel host did not stop")
		}
	})
	var endpoint Endpoints
	select {
	case endpoint = <-ready:
	case <-exited:
		t.Fatalf("duel host failed to start: %v", hostErr)
	case <-ctx.Done():
		t.Fatal("duel host did not start")
	}
	call := func(method, path, token string, input, output any, status int) {
		t.Helper()
		requestDuel(t, ctx, endpoint.HTTP, method, path, token, input, output, status)
	}
	register := func(name string) (identity.Session, characters.Profile) {
		t.Helper()
		login := map[string]string{"email": name + "@duel.example", "password": "duel-fixture-password"}
		call("POST", "/v1/accounts", "", map[string]string{"email": login["email"], "password": login["password"], "display_name": name}, nil, 201)
		var session identity.Session
		call("POST", "/v1/sessions", "", login, &session, 201)
		var character characters.Profile
		call("POST", "/v1/characters", session.AccessToken, map[string]string{"name": name}, &character, 201)
		return session, character
	}
	left, one := register("Left")
	right, two := register("Right")
	call("GET", "/v1/admin/rooms", left.AccessToken, nil, nil, 404)
	call("GET", "/v1/scoreboards", left.AccessToken, nil, nil, 404)
	var room directory.RoomView
	call("POST", "/v1/rooms", left.AccessToken, directory.CreateRoom{Name: "Practice", Mode: "duel"}, &room, 201)
	path := "/v1/rooms/" + room.ID
	reserve := map[string]string{"character_id": one.ID}
	call("POST", path+"/reservations", right.AccessToken, reserve, nil, 404)
	var grant admission.Grant
	call("POST", path+"/reservations", left.AccessToken, reserve, &grant, 201)
	if grant.Room.Node.ID != endpoint.Node || grant.Room.Node.UDP != endpoint.UDP {
		t.Fatalf("seat did not route to the production listener: %+v", grant.Room.Node)
	}
	peer, initial := joinDuel(t, ctx, sockets, grant, nil)
	if initial.GetActorId() == 0 || len(initial.GetResumeToken()) == 0 {
		t.Fatalf("managed seat did not issue resume credentials: %v", initial)
	}
	peer.socket.Close()
	resumePath := path + "/members/" + one.ID + "/reconnect"
	call("GET", resumePath, right.AccessToken, nil, nil, 404)
	var location admission.SeatLocation
	call("GET", resumePath, left.AccessToken, nil, &location, 200)
	if location.State != "ready" || location.Node == nil || location.Node.ID != endpoint.Node || location.Generation == "" {
		t.Fatalf("invalid durable seat location: %+v", location)
	}
	_, resumed := joinDuel(t, ctx, sockets, grant, initial.GetResumeToken())
	if resumed.GetActorId() != initial.GetActorId() || resumed.GetBaseline().GetEpoch() != initial.GetBaseline().GetEpoch() {
		t.Fatalf("reconnect changed the seat: %v -> %v", initial.GetActorId(), resumed.GetActorId())
	}
	call("DELETE", path, right.AccessToken, nil, nil, 403)
	call("DELETE", path, left.AccessToken, nil, nil, 204)
	call("GET", resumePath, left.AccessToken, nil, nil, 404)
	assertClosed(t, ctx, db, room.ID)

	var first, second matchmaking.Status
	call("POST", "/v1/matchmaking", left.AccessToken, matchmaking.Request{Mode: "duel", CharacterID: one.ID}, &first, 201)
	if first.State != "queued" {
		t.Fatalf("single player matched without an opponent: %s", first.State)
	}
	call("POST", "/v1/matchmaking", right.AccessToken, matchmaking.Request{Mode: "duel", CharacterID: two.ID}, &second, 201)
	for first.Grant == nil || second.Grant == nil {
		call("GET", "/v1/matchmaking/current", left.AccessToken, nil, &first, 200)
		call("GET", "/v1/matchmaking/current", right.AccessToken, nil, &second, 200)
		select {
		case <-ctx.Done():
			t.Fatalf("match did not grant both seats: %s, %s", first.State, second.State)
		case <-time.After(25 * time.Millisecond):
		}
	}
	if first.State != "matched" || second.State != "matched" || first.Grant.Room.ID != second.Grant.Room.ID ||
		first.Grant.Room.Node.ID != endpoint.Node || first.Grant.Character != one.ID || second.Grant.Character != two.ID {
		t.Fatalf("scheduler did not assign two owned seats on one host: %s, %s", first.State, second.State)
	}
	attacker, a := joinDuel(t, ctx, sockets, *first.Grant, nil)
	_, b := joinDuel(t, ctx, sockets, *second.Grant, nil)
	if a.GetActorId() == b.GetActorId() || a.GetBaseline().GetEpoch() != b.GetBaseline().GetEpoch() {
		t.Fatal("matched players did not join the same authority")
	}
	attacker.send(t, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: a.GetBaseline().GetEpoch(), Sequence: 1, Kind: strikeKind, IssuedTick: a.GetBaseline().GetTick(),
	}}})
	result := attacker.wait(t, ctx, func(packet *wire.Packet) bool { return packet.GetResult() != nil }, nil).GetResult()
	if result.GetCode() != wire.ResultCode_RESULT_CODE_APPLIED || !bytes.Equal(result.GetPayload(), []byte{1}) {
		t.Fatalf("matched duel did not apply a Go-world strike: %v", result)
	}
	t.Run("draining_excludes_placements_while_renewing", func(t *testing.T) {
		stopHost()
		assertDrainLease(t, ctx, db, endpoint.Node, func() {
			requestDuel(t, ctx, endpoint.HTTP, "POST", "/v1/rooms", left.AccessToken,
				directory.CreateRoom{Name: "Late placement", Mode: "duel"}, nil, http.StatusConflict)
		})
	})
	select {
	case <-exited:
		if hostErr != nil {
			t.Fatal(hostErr)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("duel host did not release its lease")
	}
	assertClosed(t, ctx, db, first.Grant.Room.ID)
	var hosted bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM room_hosts WHERE id = $1)`, endpoint.Node).Scan(&hosted); err != nil || hosted {
		t.Fatalf("shutdown left its production lease: %v (%v)", hosted, err)
	}
}

func assertDrainLease(t *testing.T, ctx context.Context, db *sql.DB, node string, checkPlacement func()) {
	t.Helper()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	var initial time.Time
	for {
		var accepts, active bool
		var until time.Time
		err := db.QueryRowContext(ctx, `SELECT accepts_rooms, lease_until > clock_timestamp(), lease_until
			FROM room_hosts WHERE id = $1`, node).Scan(&accepts, &active, &until)
		if err != nil || !active {
			t.Fatalf("lease did not survive drain: active=%t %v", active, err)
		}
		if !accepts && initial.IsZero() {
			initial = until
			checkPlacement()
		}
		if !initial.IsZero() {
			if accepts {
				t.Fatal("lease renewal reopened room placement during drain")
			}
			if until.After(initial) {
				return
			}
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func assertClosed(t *testing.T, ctx context.Context, db *sql.DB, room string) {
	t.Helper()
	var remains bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM hosted_rooms WHERE id=$1)
		OR EXISTS (SELECT FROM hosted_seats WHERE room_id=$1)`, room).Scan(&remains)
	if err != nil || remains {
		t.Fatalf("closed room retained its directory or seats: %v (%v)", remains, err)
	}
}

func requestDuel(t *testing.T, ctx context.Context, origin, method, path, token string, input, output any, status int) {
	t.Helper()
	var body []byte
	if input != nil {
		var err error
		body, err = json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, origin+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != status {
		t.Fatalf("%s %s status %d, want %d: %s (%v)", method, path, response.StatusCode, status, data, err)
	}
	if output != nil {
		if err := json.Unmarshal(data, output); err != nil {
			t.Fatal(err)
		}
	}
}

type duelPeer struct {
	socket     *gns.Endpoint
	connection netcode.Connection
}

func joinDuel(t *testing.T, ctx context.Context, sockets *gns.Library, grant admission.Grant, resume []byte) (duelPeer, *wire.Welcome) {
	t.Helper()
	var ticket []byte
	if len(resume) == 0 {
		var err error
		ticket, err = base64.RawURLEncoding.DecodeString(grant.Ticket)
		if err != nil {
			t.Fatal(err)
		}
	}
	socket, connection, err := sockets.Dial(grant.Room.Node.UDP, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { socket.Close() })
	peer := duelPeer{socket, connection}
	packet := peer.wait(t, ctx, func(packet *wire.Packet) bool { return packet.GetWelcome() != nil }, func() {
		peer.send(t, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{Version: netcode.ProtocolVersion,
			Room: grant.Room.ID, Ticket: ticket, ResumeToken: resume}}})
	})
	return peer, packet.GetWelcome()
}

func (p duelPeer) send(t *testing.T, packet *wire.Packet) {
	t.Helper()
	data, err := proto.Marshal(packet)
	if err != nil {
		t.Fatal(err)
	}
	if accepted, err := p.socket.Send(p.connection, data, netcode.Reliable); err != nil || !accepted {
		t.Fatalf("send duel packet: accepted=%v (%v)", accepted, err)
	}
}

func (p duelPeer) wait(t *testing.T, ctx context.Context, match func(*wire.Packet) bool, connected func()) *wire.Packet {
	t.Helper()
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := p.socket.Pump(); err != nil {
			t.Fatal(err)
		}
		for {
			event, found, err := p.socket.Read()
			if err != nil {
				t.Fatal(err)
			}
			if !found {
				break
			}
			if event.Kind == netcode.Connected && connected != nil {
				connected()
			}
			if event.Kind != netcode.Message {
				continue
			}
			packet := new(wire.Packet)
			if err := proto.Unmarshal(event.Data, packet); err != nil {
				t.Fatal(err)
			}
			if packet.GetFailure() != nil {
				t.Fatalf("duel protocol rejected the request: %v", packet.GetFailure().GetCode())
			}
			if match(packet) {
				return packet
			}
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	t.Fatal("timed out waiting for a duel UDP response")
	return nil
}
