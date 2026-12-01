//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"google.golang.org/protobuf/proto"
)

func TestBackendHTTPAndManagedUDP(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("build astra_native.dll and run server/scripts/test_postgresql.py")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := game.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err := game.RegisterFarmConfig(ctx, store.Configs); err != nil {
		t.Fatal(err)
	}
	lib, err := Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true

	sockets := testSockets(t)
	transport, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	network, err := netcode.NewServer(transport, config)
	if err != nil {
		transport.Close()
		t.Fatal(err)
	}
	defer network.Close()
	go network.Run(ctx)
	address := fmt.Sprintf("127.0.0.1:%d", transport.Port())
	arena := netcode.DefaultRoomConfig()
	arena.MaxPlayers = ArenaPlayerCapacity
	rewards := backend.NewRewardQueue(store, backend.DefaultRewardCommitTimeout)
	rooms, err := backend.NewRooms(network, roomdirectory.Node{ID: "test", UDP: address, API: "http://127.0.0.1", DirectIP: true},
		[]backend.Mode{{Key: "arena", Options: netcode.RoomOptions{
			Config: arena, NewWorld: lib.NewArena,
			CommitEvents: game.OnDefeat(rewards.SubmitRoomResult, "arena", ArenaDefeatedEvent, ArenaNPC, 25, backend.ItemStack{Key: "arena-medal", Quantity: 1}),
		}}, {Key: farm.Mode, Persistent: true, Options: netcode.RoomOptions{
			Config: netcode.DefaultRoomConfig(), NewWorld: farm.NewWorld, Initial: []byte(`{"plots":{}}`),
			StateGraphs: []*netcode.StateGraph{farm.FarmGraphSchema()},
		}}})
	if err != nil {
		t.Fatal(err)
	}
	api, err := backend.NewAPI(store, rooms, backend.APIOptions{Rewards: rewards, Templates: []backend.CharacterTemplate{{
		Key: "vanguard", Name: "海军先锋", Initial: json.RawMessage(`{"level":1}`),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	gameplay := &game.Service{Configs: store.Configs, FarmWorld: rooms}
	gameplay.RegisterFarmRoutes(api)
	host := httptest.NewServer(api)
	defer host.Close()

	call := func(method, path, token string, body, output any, status int, key ...string) {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(ctx, method, host.URL+path, bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		if len(key) != 0 {
			request.Header.Set("Idempotency-Key", key[0])
		} else if method == http.MethodPatch && strings.HasPrefix(path, "/v1/admin/rooms/") {
			request.Header.Set("Idempotency-Key", rand.Text())
		}
		response, err := host.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status {
			t.Fatalf("%s %s: status %d, want %d, body %s, read error %v", method, path, response.StatusCode, status, data, err)
		}
		if output != nil {
			if err := json.Unmarshal(data, output); err != nil {
				t.Fatal(err)
			}
		}
	}
	newPlayer := func(name string) (backend.Session, backend.Character) {
		username, password := strings.ToLower(rand.Text()), rand.Text()
		call("POST", "/v1/accounts", "", map[string]string{"username": username, "password": password, "display_name": name}, nil, 201)
		var session backend.Session
		call("POST", "/v1/sessions", "", map[string]string{"username": username, "password": password}, &session, 201)
		var character backend.Character
		call("POST", "/v1/characters", session.AccessToken, map[string]string{"name": name, "template": "vanguard"}, &character, 201)
		return session, character
	}
	a, first := newPlayer("玛琳")
	b, second := newPlayer("领航员")
	c, third := newPlayer("观众")
	adminUsername, adminPassword := strings.ToLower(rand.Text()), rand.Text()
	if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: adminUsername, DisplayName: "运营", Password: adminPassword}, backend.Admin); err != nil {
		t.Fatal(err)
	}
	var operator backend.Session
	credentials := map[string]string{"username": adminUsername, "password": adminPassword}
	call("POST", "/v1/admin/sessions", "", map[string]string{"identifier": adminUsername, "password": adminPassword}, &operator, 201)
	call("GET", "/v1/admin/dashboard", a.AccessToken, nil, nil, 403)
	call("GET", "/v1/characters", operator.AccessToken, nil, nil, 403)
	var gameAdmin backend.Session
	call("POST", "/v1/sessions", "", credentials, &gameAdmin, 201)
	call("GET", "/v1/admin/dashboard", gameAdmin.AccessToken, nil, nil, 403)
	var room roomdirectory.RoomView
	call("POST", "/v1/rooms", a.AccessToken, roomdirectory.CreateRoom{Name: "双人演练", Mode: "arena"}, &room, 201)
	path := "/v1/rooms/" + room.ID
	adminRoom := "/v1/admin/rooms/" + room.ID + "/admission"
	call("PATCH", adminRoom, operator.AccessToken, map[string]bool{"accepting": false}, nil, 200)
	call("POST", path+"/reservations", a.AccessToken, map[string]string{"character_id": first.ID}, nil, 409)
	call("PATCH", adminRoom, operator.AccessToken, map[string]bool{"accepting": true}, nil, 200)
	var dashboard backend.Dashboard
	call("GET", "/v1/admin/dashboard", operator.AccessToken, nil, &dashboard, 200)
	if len(dashboard.Rooms) != 1 || len(dashboard.Modes) == 0 || !dashboard.Rooms[0].Accepting {
		t.Fatal("operator could not observe the changed room")
	}
	call("POST", path+"/reservations", b.AccessToken, map[string]string{"character_id": first.ID}, nil, 404)
	call("POST", "/v1/presence", a.AccessToken, nil, nil, 204)
	call("POST", "/v1/presence", b.AccessToken, nil, nil, 204)
	var party backend.Party
	call("POST", "/v1/parties", a.AccessToken, map[string]int{"capacity": 2}, &party, 201)
	partyPath := "/v1/parties/" + party.ID
	var invite backend.PartyInvite
	call("POST", partyPath+"/invites", a.AccessToken, map[string]string{"account_id": b.ID}, &invite, 201)
	accept := partyPath + "/invites/" + invite.ID + "/accept"
	call("POST", accept, c.AccessToken, nil, nil, 404)
	call("POST", accept, b.AccessToken, nil, &party, 200)
	if len(party.Members) != 2 || !party.Members[0].Online || !party.Members[1].Online {
		t.Fatal("accepted party lacks members or presence")
	}
	group := matchmaking.Request{Mode: "arena", PartyID: party.ID, RoomID: room.ID}
	call("POST", "/v1/matchmaking", a.AccessToken, group, nil, 409)
	call("PATCH", partyPath+"/members/me", a.AccessToken, map[string]any{"character_id": first.ID, "ready": true}, nil, 204)
	call("PATCH", partyPath+"/members/me", b.AccessToken, map[string]any{"character_id": second.ID, "ready": true}, nil, 204)
	var matchA, matchB matchmaking.Status
	call("POST", "/v1/matchmaking", a.AccessToken, group, &matchA, 201)
	call("GET", "/v1/matchmaking/current", b.AccessToken, nil, &matchB, 200)
	if matchA.State != "matched" || matchB.State != "matched" || matchA.Grant == nil || matchB.Grant == nil ||
		matchA.Grant.Character != first.ID || matchB.Grant.Character != second.ID || matchA.Grant.Ticket == matchB.Grant.Ticket {
		t.Fatal("party members did not receive their own room grants")
	}
	grantA, grantB := *matchA.Grant, *matchB.Grant
	call("POST", path+"/reservations", c.AccessToken, map[string]string{"character_id": third.ID}, nil, 409)
	call("DELETE", path, b.AccessToken, nil, nil, 403)

	connect := func(grant admission.Grant, resumeToken []byte) (*gns.Endpoint, netcode.Connection, *wire.Packet) {
		t.Helper()
		var ticket []byte
		if len(resumeToken) == 0 {
			var err error
			ticket, err = base64.RawURLEncoding.DecodeString(grant.Ticket)
			if err != nil {
				t.Fatal(err)
			}
		}
		endpoint, connection, err := sockets.Dial(address, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { endpoint.Close() })
		packet := &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
			Version: netcode.ProtocolVersion, Room: grant.Room.ID, Ticket: ticket, ResumeToken: resumeToken,
		}}}
		reply := waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool {
			if event.Kind == netcode.Connected {
				sendUDP(t, endpoint, connection, packet)
			}
			return event.Kind == netcode.Message
		}, func(packet *wire.Packet) bool { return packet.GetWelcome() != nil || packet.GetFailure() != nil })
		return endpoint, connection, reply
	}
	endpointA, _, packetA := connect(grantA, nil)
	endpointB, connectionB, packetB := connect(grantB, nil)
	firstWelcome, secondWelcome := packetA.GetWelcome(), packetB.GetWelcome()
	if firstWelcome == nil || secondWelcome == nil || firstWelcome.GetActorId() == secondWelcome.GetActorId() ||
		firstWelcome.GetBaseline().GetEpoch() != secondWelcome.GetBaseline().GetEpoch() {
		t.Fatalf("both accounts must join the same UDP room: %v / %v", packetA, packetB)
	}
	var resources struct {
		TransportConnections int `json:"transport_connections"`
		Process              struct {
			PID int `json:"pid"`
		} `json:"process"`
	}
	call("GET", "/v1/admin/host/resources", a.AccessToken, nil, nil, 403)
	call("GET", "/v1/admin/host/resources", operator.AccessToken, nil, &resources, 200)
	if resources.TransportConnections != 2 || resources.Process.PID != os.Getpid() {
		t.Fatalf("resource report did not reflect two real UDP connections: %+v", resources)
	}
	_, _, replayed := connect(grantB, nil)
	if replayed.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_UNAUTHORIZED {
		t.Fatalf("join ticket was reusable: %v", replayed)
	}
	sendUDP(t, endpointB, connectionB, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: secondWelcome.GetBaseline().GetEpoch(), Sequence: 1, Kind: ArenaAttackBuff,
		IssuedTick: secondWelcome.GetBaseline().GetTick(),
		View:       &wire.RenderView{FromTick: secondWelcome.GetBaseline().GetTick(), ToTick: secondWelcome.GetBaseline().GetTick()},
	}}})
	applied := waitForUDP(t, ctx, endpointB, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool { return packet.GetResult() != nil })
	if applied.GetResult().GetCode() != wire.ResultCode_RESULT_CODE_APPLIED {
		t.Fatalf("managed seat could not take a combat action: %v", applied)
	}
	endpointA.Close()
	_, _, resumed := connect(grantA, firstWelcome.GetResumeToken())
	if resumed.GetWelcome().GetActorId() != firstWelcome.GetActorId() {
		t.Fatalf("resume did not keep the same seat: %v", resumed)
	}
	call("DELETE", path+"/members/"+first.ID, a.AccessToken, nil, nil, 204)
	call("POST", path+"/reservations", c.AccessToken, map[string]string{"character_id": third.ID}, nil, 201)
	_, _, stale := connect(grantA, firstWelcome.GetResumeToken())
	if stale.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
		t.Fatalf("leaving did not revoke the resume token: %v", stale)
	}
	call("DELETE", path, a.AccessToken, nil, nil, 204)
	soloA := matchmaking.Request{Mode: "arena", CharacterID: first.ID}
	soloC := matchmaking.Request{Mode: "arena", CharacterID: third.ID}
	call("POST", "/v1/matchmaking", a.AccessToken, soloA, &matchA, 201)
	if matchA.State != "queued" {
		t.Fatal("single player matched without a partner")
	}
	call("DELETE", "/v1/matchmaking/current", a.AccessToken, nil, nil, 204)
	call("GET", "/v1/matchmaking/current", a.AccessToken, nil, &matchA, 200)
	if matchA.State != "idle" {
		t.Fatal("cancel did not clear the queue")
	}
	call("POST", "/v1/matchmaking", c.AccessToken, soloC, &matchB, 201)
	call("POST", "/v1/matchmaking", a.AccessToken, soloA, &matchA, 201)
	call("GET", "/v1/matchmaking/current", c.AccessToken, nil, &matchB, 200)
	if matchA.State != "matched" || matchB.State != "matched" || matchA.Grant.Room.ID != matchB.Grant.Room.ID {
		t.Fatal("players from the queue did not match into the same room")
	}
	call("POST", "/v1/admin/accounts/"+c.ID+"/ban", operator.AccessToken, map[string]any{"minutes": 5, "reason": "test"}, nil, 204)
	call("GET", "/v1/characters", c.AccessToken, nil, nil, 401)
	call("DELETE", "/v1/admin/accounts/"+c.ID+"/ban", operator.AccessToken, nil, nil, 204)
	var events []backend.AuditEvent
	call("GET", "/v1/admin/audit?actor_id="+operator.ID, operator.AccessToken, nil, &events, 200)
	if len(events) != 4 || events[0].Action != "remove_ban" || events[1].Action != "ban" || events[1].Outcome != "success" {
		t.Fatalf("operator changes were not audited: %v", events)
	}
	{
		farmer, plantingCharacter := newPlayer("农场旅人")
		var farmRoom roomdirectory.RoomView
		call("POST", "/v1/rooms", farmer.AccessToken, roomdirectory.CreateRoom{Name: "农田", Mode: farm.Mode}, &farmRoom, 201)
		path := "/v1/rooms/" + farmRoom.ID
		body := map[string]string{"character_id": plantingCharacter.ID, "operation": "plant"}
		key := rand.Text()
		call("POST", path+"/farm/1", farmer.AccessToken, body, nil, 403, key)
		var grant admission.Grant
		call("POST", path+"/reservations", farmer.AccessToken, map[string]string{"character_id": plantingCharacter.ID}, &grant, 201)
		_, _, entered := connect(grant, nil)
		if entered.GetWelcome() == nil {
			t.Fatalf("farmer could not join the authority: %v", entered)
		}
		var planted game.FarmReceipt
		call("POST", path+"/farm/1", farmer.AccessToken, body, &planted, 200, key)
		for {
			var ripe bool
			err := store.DB().QueryRowContext(ctx, `SELECT (state_data#>>'{plots,1,ready_at}')::timestamptz <= statement_timestamp()
				FROM world_states WHERE id = $1`, farmRoom.WorldID).Scan(&ripe)
			if err != nil {
				t.Fatal(err)
			}
			if ripe {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
		body["operation"] = "harvest"
		var harvested, replay game.FarmReceipt
		key = rand.Text()
		call("POST", path+"/farm/1", farmer.AccessToken, body, &harvested, 200, key)
		call("POST", path+"/farm/1", farmer.AccessToken, body, &replay, 200, key)
		if harvested.Reward == nil || replay.Reward == nil || *harvested.Reward != *replay.Reward ||
			harvested.ID != replay.ID || harvested.Revision != planted.Revision+1 {
			t.Fatalf("farm did not commit one harvest: %+v / %+v", harvested, replay)
		}
		call("DELETE", path+"/members/"+plantingCharacter.ID, farmer.AccessToken, nil, nil, 204)
		call("POST", path+"/farm/2", farmer.AccessToken, body, nil, 403, rand.Text())
		call("DELETE", path, farmer.AccessToken, nil, nil, 204)
	}
	if client := os.Getenv("ASTRA_CLIENT_TEST_DLL"); client != "" {
		settlement, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		liveDone := make(chan struct{})
		go func() {
			defer close(liveDone)
			api.RunLive(settlement)
		}()
		go func() {
			defer close(done)
			api.RunRewardDelivery(settlement)
		}()
		output, err := exec.CommandContext(ctx, "dotnet", client, "backend-platform", host.URL).CombinedOutput()
		stop()
		<-done
		<-liveDone
		t.Logf("%s", output)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func sendUDP(t *testing.T, endpoint *gns.Endpoint, connection netcode.Connection, packet *wire.Packet) {
	t.Helper()
	data, err := proto.Marshal(packet)
	if err != nil {
		t.Fatal(err)
	}
	if accepted, err := endpoint.Send(connection, data, netcode.Reliable); err != nil || !accepted {
		t.Fatalf("send UDP: %v", err)
	}
}

func waitForUDP(t *testing.T, ctx context.Context, endpoint *gns.Endpoint,
	wantEvent func(netcode.TransportEvent) bool, wantPacket func(*wire.Packet) bool) *wire.Packet {
	t.Helper()
	for ctx.Err() == nil {
		if err := endpoint.Pump(); err != nil {
			t.Fatal(err)
		}
		event, exists, err := endpoint.Read()
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		if wantEvent(event) {
			var packet wire.Packet
			if err := proto.Unmarshal(event.Data, &packet); err != nil {
				t.Fatal(err)
			}
			if wantPacket(&packet) {
				return &packet
			}
		}
	}
	t.Fatalf("UDP response: %v", ctx.Err())
	return nil
}
