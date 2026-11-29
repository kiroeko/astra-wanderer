//go:build windows && amd64

package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"google.golang.org/protobuf/proto"
)

const recoveryProcessKey = "ASTRA_RECOVERY_PROCESS_FIXTURE"

func recoveryNativeHost(t *testing.T, ctx context.Context, store *Store, lib *gns.Library, key string) (*Rooms, Mode) {
	t.Helper()
	socket, err := lib.Listen("127.0.0.1:0", 8, true)
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(socket, config)
	if err != nil {
		_ = socket.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	mode := Mode{Key: "recover-process", Options: netcode.RoomOptions{Ruleset: "recover-process/v1",
		Config: netcode.DefaultRoomConfig(), Recovery: &netcode.RoomRecovery{},
		NewWorld: func([]byte) (netcode.World, error) { return &recoveryTestWorld{}, nil }}}
	address := fmt.Sprintf("127.0.0.1:%d", socket.Port())
	rooms, err := NewRooms(network, roomdirectory.Node{ID: rand.Text(), API: "http://" + address, UDP: address, DirectIP: true}, []Mode{mode})
	if err != nil {
		t.Fatal(err)
	}
	if err := publishTestCluster(ctx, rooms, store, key, HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rooms.ReleaseHost(context.Background()) })
	if _, err := NewAPI(store, rooms, APIOptions{Templates: []CharacterTemplate{{Key: "fixture", Name: "Fixture",
		Initial: json.RawMessage(`{}`)}}}); err != nil {
		t.Fatal(err)
	}
	go func() { _ = network.Run(ctx) }()
	return rooms, mode
}

// Invoked only in the owning host subprocess. The parent force-stops this
// process after the PostgreSQL commit and observes natural lease expiry.
func TestPostgresRoomCheckpointSourceProcess(t *testing.T) {
	key := os.Getenv(recoveryProcessKey)
	if key == "" {
		t.Skip("run TestPostgresRoomCheckpointSurvivesNativeHostTermination")
	}
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	store := testPostgresStore(t)
	lib, err := gns.Load(os.Getenv("ASTRA_NATIVE_DLL"))
	if err != nil {
		t.Fatal(err)
	}
	host, mode := recoveryNativeHost(t, ctx, store, lib, key)
	players := make([]Character, 2)
	for i := range players {
		session, character := roomTestPlayer(t, ctx, store)
		character.roomAccess = &admission.AccessRef{Session: session.SessionID}
		players[i] = character
	}
	view, err := host.create(ctx, players[0].AccountID, roomdirectory.CreateRoom{Name: "Recovery process", Mode: mode.Key}, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := host.Reserve(ctx, view.ID, players)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(grants)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("RECOVERY_ROOM %s\n", encoded)
	input := bufio.NewScanner(os.Stdin)
	if !input.Scan() || input.Text() != "checkpoint" {
		t.Fatal("parent disconnected without a checkpoint request")
	}
	room, found := host.localRoom(view.ID)
	if !found {
		t.Fatal("source runtime was not registered")
	}
	checkpoint, err := room.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.directory.saveCheckpoint(ctx, checkpoint); err != nil {
		t.Fatal(err)
	}
	fmt.Println("RECOVERY_DURABLE")
	if input.Scan() {
		t.Fatal("owning host process continued after the crash request")
	}
}

func TestPostgresRoomCheckpointSurvivesNativeHostTermination(t *testing.T) {
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL to exercise the native UDP bridge")
	}
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	lib, err := gns.Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	key := rand.Text() + rand.Text()
	process := exec.CommandContext(ctx, executable, "-test.run=^TestPostgresRoomCheckpointSourceProcess$", "-test.v")
	process.Env = append(os.Environ(), recoveryProcessKey+"="+key)
	process.Stderr = os.Stderr
	pipe, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if process.ProcessState == nil {
			_ = process.Process.Kill()
			_ = process.Wait()
		}
	}()
	reader := bufio.NewScanner(out)
	waitForLine := func(prefix string) string {
		t.Helper()
		for reader.Scan() {
			if text, found := strings.CutPrefix(reader.Text(), prefix); found {
				return text
			}
			t.Log(reader.Text())
		}
		t.Fatalf("source process stopped before %q: %v", prefix, reader.Err())
		return ""
	}
	var grants []admission.Grant
	if err := json.Unmarshal([]byte(waitForLine("RECOVERY_ROOM ")), &grants); err != nil || len(grants) != 2 {
		t.Fatalf("source process returned invalid grants: %v", err)
	}
	first := grants[0].Room
	clients := make([]*disconnectGNSClient, 0, len(grants))
	for _, grant := range grants {
		ticket, err := base64.RawURLEncoding.DecodeString(grant.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, dialDisconnectGNS(t, ctx, lib, first.Node.UDP, first.ID, ticket, nil))
	}
	issued := clients[0].welcome.Baseline
	action := &wire.Action{Epoch: issued.Epoch, Sequence: 1, IssuedTick: issued.Tick, Kind: 1}
	confirmed := sendRecoveryAction(t, ctx, clients[0], action)
	if confirmed.Code != wire.ResultCode_RESULT_CODE_APPLIED {
		t.Fatalf("original host did not apply the action: %v", confirmed)
	}
	if _, err := fmt.Fprintln(pipe, "checkpoint"); err != nil {
		t.Fatal(err)
	}
	waitForLine("RECOVERY_DURABLE")
	var active bool
	if err := store.db.QueryRowContext(ctx, `SELECT lease_until > clock_timestamp() FROM room_hosts WHERE id = $1`, first.Node.ID).Scan(&active); err != nil || !active {
		t.Fatalf("source process had no live lease before termination: %v", err)
	}
	crash := time.Now()
	if err := process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := process.Wait(); err == nil {
		t.Fatal("source process exited normally")
	}
	_ = pipe.Close()
	readerDirectory := roomDirectory{store: store}
	var retained retainedRoomCheckpoint
	analyticsEventually(t, ctx, func() bool {
		var err error
		retained, err = readerDirectory.loadRecoveryCandidate(ctx, first.ID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	})
	t.Logf("source PID %d terminated, exact checkpoint available after %s", process.Process.Pid, time.Since(crash).Round(time.Millisecond))
	identity, err := netcode.InspectRecoveryCheckpoint(retained.Data)
	if err != nil || identity.Epoch != clients[0].welcome.Baseline.Epoch || len(identity.Principals) != 2 {
		t.Fatalf("retained checkpoint differs from the actual room: %+v %v", identity, err)
	}
	target, mode := recoveryNativeHost(t, ctx, store, lib, key)
	claim, err := target.directory.claimRecovery(ctx, retained, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	mode.Options.Recovery = &netcode.RoomRecovery{Checkpoint: retained.Data, Publish: func(room *netcode.Room) error {
		return target.directory.completeRecovery(ctx, claim, room)
	}}
	if _, err := target.network.AddRoom(first.ID, mode.Options); err != nil {
		t.Fatal(err)
	}
	visible, err := target.directory.room(ctx, first.ID)
	if err != nil || visible.Node.ID != target.node.ID || visible.ID != first.ID {
		t.Fatalf("wrong directory endpoint after process loss: %+v %v", visible, err)
	}
	for i, original := range clients {
		rejoined := dialDisconnectGNS(t, ctx, lib, visible.Node.UDP, visible.ID, nil, original.welcome.ResumeToken)
		if rejoined.welcome.ActorId != original.welcome.ActorId || rejoined.welcome.Baseline.Epoch != identity.Epoch ||
			netcode.Tick(rejoined.welcome.Baseline.Tick) <= identity.Tick {
			t.Fatalf("process loss changed authority seat or timeline: %v", rejoined.welcome)
		}
		if i == 0 {
			retried := sendRecoveryAction(t, ctx, rejoined, action)
			if rejoined.welcome.LastActionSequence != action.Sequence || !proto.Equal(confirmed, retried) {
				t.Fatalf("the durable checkpoint discarded an acknowledged command: %v vs %v", confirmed, retried)
			}
		}
		rejoined.awaitTick(t, ctx, rejoined.welcome.Baseline.Tick)
	}
}

func sendRecoveryAction(t *testing.T, ctx context.Context, client *disconnectGNSClient, action *wire.Action) *wire.ActionResult {
	t.Helper()
	data, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Action{Action: action}})
	if err != nil {
		t.Fatal(err)
	}
	if accepted, err := client.endpoint.Send(client.connection, data, netcode.Reliable); !accepted || err != nil {
		t.Fatalf("send GNS action: %v %v", accepted, err)
	}
	var result *wire.ActionResult
	analyticsEventually(t, ctx, func() bool {
		if err := client.endpoint.Pump(); err != nil {
			t.Fatal(err)
		}
		for {
			event, available, err := client.endpoint.Read()
			if err != nil {
				t.Fatal(err)
			}
			if !available {
				return false
			}
			if event.Kind == netcode.Message {
				var response wire.Packet
				if err := proto.Unmarshal(event.Data, &response); err != nil {
					t.Fatal(err)
				}
				if result = response.GetResult(); result != nil {
					return true
				}
			}
		}
	})
	return result
}
