//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"google.golang.org/protobuf/proto"
)

func TestPostgresNativeArenaContinuesAfterProductionHostLoss(t *testing.T) {
	checkProductionArenaHostLoss(t, false)
}

func TestPostgresGameDeviceTakeoverSurvivesHostLoss(t *testing.T) {
	checkProductionArenaHostLoss(t, true)
}

func checkProductionArenaHostLoss(t *testing.T, takeOver bool) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("run with a disposable PostgreSQL fixture and the built GNS/C++ bridge")
	}
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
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
	work := t.TempDir()
	bin := buildProductionRecoveryHost(t, ctx, work)
	mode := map[string]any{"arena_recovery": true, "enabled_modes": []string{"arena"}, "special_room_modes": []string{"arena"}}
	node := map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
		"cluster_key": rand.Text() + rand.Text(), "dll": dll, "effect_journal_directory": filepath.Join(work, "effects")}
	config := filepath.Join(work, "configured.json")
	settings, _ := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn}, "host": node, "gameplay": mode})
	if err := os.WriteFile(config, settings, 0600); err != nil {
		t.Fatal(err)
	}
	original, source := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())

	players := make([]backend.Session, ArenaPlayerCapacity)
	characters := make([]backend.Character, ArenaPlayerCapacity)
	var pilotLogin sessions.PasswordLogin
	for i := range players {
		username, password := strings.ToLower(rand.Text()), rand.Text()
		characters[i] = registerFixtureCampaignPlayer(t, ctx, store, original, username, password, "Recovery pilot",
			json.RawMessage(`{"level":1,"positions":{"arena":{"x":2500,"z":0}},"attributes":{"max_health":10000,"attack_damage":60,"attack_range":1200}}`))
		players[i], err = store.Login(ctx, username, password)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			pilotLogin = sessions.PasswordLogin{Username: username, Password: password}
		}
	}
	var room roomdirectory.RoomView
	if code, err := nativeRecoveryHTTP(ctx, original+"/v1/rooms", players[0].AccessToken,
		roomdirectory.CreateRoom{Name: "Keep this arena", Mode: "arena"}, &room); err != nil || code != http.StatusCreated {
		t.Fatalf("create arena: %d %v", code, err)
	}
	sockets := testSockets(t)
	connect := func(node roomdirectory.Node, ticket, resume []byte) (*gns.Endpoint, netcode.Connection, *wire.Packet) {
		t.Helper()
		endpoint, connection, err := sockets.Dial(node.UDP, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { endpoint.Close() })
		reply := waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool {
			if event.Kind == netcode.Connected {
				sendUDP(t, endpoint, connection, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
					Version: netcode.ProtocolVersion, Room: room.ID, Ticket: ticket, ResumeToken: resume,
				}}})
			}
			return event.Kind == netcode.Message
		}, func(packet *wire.Packet) bool { return packet.GetWelcome() != nil || packet.GetFailure() != nil })
		return endpoint, connection, reply
	}
	join := func(node roomdirectory.Node, ticket, resume []byte) (*gns.Endpoint, netcode.Connection, *wire.Welcome) {
		t.Helper()
		endpoint, connection, reply := connect(node, ticket, resume)
		if reply.GetWelcome() == nil {
			t.Fatalf("real host rejected join: %v", reply.GetFailure())
		}
		acknowledgeProductionWelcome(t, endpoint, connection, reply.GetWelcome())
		return endpoint, connection, reply.GetWelcome()
	}
	wells := make([]*wire.Welcome, ArenaPlayerCapacity)
	var pilot *gns.Endpoint
	var link netcode.Connection
	for i, character := range characters {
		var grant admission.Grant
		if code, err := nativeRecoveryHTTP(ctx, original+"/v1/rooms/"+room.ID+"/reservations", players[i].AccessToken,
			map[string]string{"character_id": character.ID}, &grant); err != nil || code != http.StatusCreated {
			t.Fatalf("reserve arena seat: %d %v", code, err)
		}
		ticket, err := base64.RawURLEncoding.DecodeString(grant.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		endpoint, conn, welcome := join(room.Node, ticket, nil)
		wells[i] = welcome
		if i == 0 {
			pilot, link = endpoint, conn
		}
	}
	var saved uint64
	awaitRecovery(t, ctx, func() bool {
		return store.DB().QueryRowContext(ctx, `SELECT tick FROM hosted_room_checkpoints WHERE room_id = $1`, room.ID).Scan(&saved) == nil
	})
	attack := func(endpoint *gns.Endpoint, conn netcode.Connection, action *wire.Action) *wire.ActionResult {
		t.Helper()
		sendUDP(t, endpoint, conn, &wire.Packet{Body: &wire.Packet_Action{Action: action}})
		result := waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
			func(packet *wire.Packet) bool { return packet.GetResult() != nil }).GetResult()
		if result.GetCode() != wire.ResultCode_RESULT_CODE_APPLIED {
			t.Fatalf("arena did not apply action %d: %v", action.Kind, result)
		}
		return result
	}
	base := waitForUDP(t, ctx, pilot, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool { return packet.GetSnapshot().GetTick() >= saved }).GetSnapshot()
	buffAction := &wire.Action{Epoch: base.Epoch, Sequence: 1, IssuedTick: base.Tick, Kind: ArenaAttackBuff,
		Payload: binary.LittleEndian.AppendUint32(nil, 0)}
	buff := attack(pilot, link, buffAction)
	awaitRecovery(t, ctx, func() bool {
		err := store.DB().QueryRowContext(ctx, `SELECT tick FROM hosted_room_checkpoints WHERE room_id = $1`, room.ID).Scan(&saved)
		return err == nil && saved >= buff.Tick
	})
	if saved >= buff.Tick+3*uint64(wells[0].TicksPerSecond) {
		t.Fatalf("source checkpoint missed the active combat buff: latest %d, activation %d", saved, buff.Tick)
	}
	target, _ := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	crash := time.Now()
	if err := source.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = source.Wait()
	resumeToken := wells[0].ResumeToken
	var replacement sessions.PasswordLoginResult
	if takeOver {
		var prompt sessions.PasswordLoginResult
		status, err := nativeRecoveryHTTP(ctx, target+"/v1/sessions", "", pilotLogin, &prompt)
		if err != nil || status != http.StatusAccepted || prompt.ConfirmSession != players[0].SessionID || prompt.Session != nil {
			t.Fatalf("expected replacement confirmation for a recoverable seat: HTTP %d (%v)", status, err)
		}
		pilotLogin.ReplaceSession = prompt.ConfirmSession
		status, err = nativeRecoveryHTTP(ctx, target+"/v1/sessions", "", pilotLogin, &replacement)
		if err != nil || status != http.StatusCreated || replacement.Session == nil ||
			replacement.Handoff == nil || replacement.Handoff.Room != room.ID {
			t.Fatalf("login after host loss did not preserve recovery of the original seat: HTTP %d (%v)", status, err)
		}
		players[0] = *replacement.Session
		resumeToken, err = base64.RawURLEncoding.DecodeString(replacement.Handoff.ResumeToken)
		if err != nil {
			t.Fatal(err)
		}
	}
	var recovered roomdirectory.RoomView
	awaitRecovery(t, ctx, func() bool {
		code, err := nativeRecoveryHTTP(ctx, target+"/v1/rooms/"+room.ID, players[0].AccessToken, nil, &recovered)
		return err == nil && code == http.StatusOK && recovered.ID == room.ID && recovered.Node.ID != room.Node.ID
	})
	t.Logf("real C++ arena published a new endpoint %s after terminating the source", time.Since(crash).Round(time.Millisecond))
	if takeOver {
		refused, _, reply := connect(recovered.Node, nil, wells[0].ResumeToken)
		refused.Close()
		if reply.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
			t.Fatal("the recovered checkpoint restored the superseded resume credential")
		}
		var grant admission.Grant
		status, err := nativeRecoveryHTTP(ctx, target+"/v1/rooms/"+room.ID+"/session-handoff/"+characters[0].ID,
			players[0].AccessToken, nil, &grant)
		if err != nil || status != http.StatusOK || grant.Room.ID != room.ID || grant.Room.Node.ID != recovered.Node.ID {
			t.Fatalf("new device could not locate the recovered original seat: HTTP %d (%v)", status, err)
		}
	}
	var newPilot *gns.Endpoint
	var newLink netcode.Connection
	var next *wire.Welcome
	for i, original := range wells {
		token := original.ResumeToken
		if i == 0 {
			token = resumeToken
		}
		endpoint, conn, welcome := join(recovered.Node, nil, token)
		if welcome.Baseline.Epoch != base.Epoch || welcome.ActorId != original.ActorId || welcome.Baseline.Tick <= saved ||
			len(welcome.Baseline.Actors) != 3 {
			t.Fatal("the recovered authority replaced a seat, NPC or epoch")
		}
		if i == 0 {
			newPilot, newLink = endpoint, conn
			var expiry uint64
			for _, actor := range welcome.Baseline.Actors {
				if actor.Id == welcome.ActorId && len(actor.Statuses) == 1 {
					expiry = actor.Statuses[0].ExpiresAtTick
				}
			}
			if expiry != buff.Tick+3*uint64(original.TicksPerSecond) {
				t.Fatalf("native buff expiry was lost across hosts: %d", expiry)
			}
		}
		next = welcome
	}
	if retry := attack(newPilot, newLink, buffAction); !proto.Equal(retry, buff) {
		t.Fatalf("replayed buff did not return the original receipt: %v / %v", retry, buff)
	}
	attack(newPilot, newLink, &wire.Action{Epoch: base.Epoch, Sequence: 2, IssuedTick: next.Baseline.Tick, Kind: ArenaMelee,
		Payload: binary.LittleEndian.AppendUint32(nil, 0)})
	var resultTick, checkpointTick uint64
	awaitRecovery(t, ctx, func() bool {
		err := store.DB().QueryRowContext(ctx, `SELECT r.tick, c.tick FROM room_reward_results r JOIN hosted_room_checkpoints c
			ON r.room_id = c.room_id AND r.room_epoch = c.room_epoch WHERE r.room_id = $1`, room.ID).Scan(&resultTick, &checkpointTick)
		return err == nil && resultTick > saved && checkpointTick >= resultTick
	})
	for _, character := range characters {
		awaitRecovery(t, ctx, func() bool {
			bag, err := store.Inventory(ctx, character.AccountID, character.ID)
			return err == nil && bag.Currencies[backend.GoldCurrency] == 25 && len(bag.Items) == 1 && bag.Items[0].Quantity == 1
		})
	}
}

func acknowledgeProductionWelcome(t *testing.T, endpoint *gns.Endpoint, connection netcode.Connection, welcome *wire.Welcome) {
	t.Helper()
	baseline := welcome.GetBaseline()
	if !welcome.GetStateLaneRequiresAck() || baseline == nil {
		t.Fatal("production host did not provide a lane handshake baseline")
	}
	sendUDP(t, endpoint, connection, &wire.Packet{Body: &wire.Packet_WelcomeAck{WelcomeAck: &wire.WelcomeAck{
		Epoch: baseline.GetEpoch(), BaselineTick: baseline.GetTick(),
	}}})
}

func buildProductionRecoveryHost(t *testing.T, ctx context.Context, work string) string {
	t.Helper()
	bin := filepath.Join(work, "astra.exe")
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/astra")
	build.Dir = "../.."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build native host: %v %s", err, output)
	}
	return bin
}

func startProductionRecoveryHost(t *testing.T, ctx context.Context, binary, config, work, key string, flags ...string) (string, *exec.Cmd) {
	t.Helper()
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings["accounts"]) == 0 {
		settings["accounts"] = json.RawMessage(`{"public_registration":true}`)
		data, err = json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		config = filepath.Join(filepath.Dir(config), "fixture-"+key+".json")
		if err := os.WriteFile(config, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(work, key+".log")
	file, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"serve", "-config", config, "-node", key}, flags...)
	process := exec.CommandContext(ctx, binary, args...)
	process.Stdout, process.Stderr = file, file
	if err := process.Start(); err != nil {
		file.Close()
		t.Fatal(err)
	}
	_ = file.Close()
	t.Cleanup(func() {
		if process.ProcessState == nil {
			_ = process.Process.Kill()
			_ = process.Wait()
		}
		if t.Failed() {
			output, _ := os.ReadFile(log)
			t.Logf("host %s: %s", key, output)
		}
	})
	var origin string
	awaitRecovery(t, ctx, func() bool {
		output, err := os.ReadFile(log)
		if err != nil {
			return false
		}
		for _, line := range bytes.Split(output, []byte{'\n'}) {
			var message struct{ Msg, HTTP string }
			if json.Unmarshal(line, &message) == nil && message.Msg == "Astra ready" {
				origin = message.HTTP
				code, err := nativeRecoveryHTTP(ctx, origin+"/readyz", "", nil, nil)
				return err == nil && code == http.StatusOK
			}
		}
		return false
	})
	return origin, process
}

func awaitRecovery(t *testing.T, ctx context.Context, done func() bool) {
	t.Helper()
	for !done() {
		select {
		case <-ctx.Done():
			t.Fatal("timed out waiting for native arena recovery")
		case <-time.After(30 * time.Millisecond):
		}
	}
}

func nativeRecoveryHTTP(ctx context.Context, url, token string, input, output any) (int, error) {
	method := http.MethodGet
	var data []byte
	if input != nil {
		method = http.MethodPost
		var err error
		if data, err = json.Marshal(input); err != nil {
			return 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if output != nil && resp.StatusCode < 400 {
		err = json.NewDecoder(resp.Body).Decode(output)
	}
	return resp.StatusCode, err
}
