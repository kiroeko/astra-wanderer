package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
	"github.com/kiroeko/astra-wanderer/server/netcode"
	"github.com/kiroeko/astra-wanderer/server/wire"
	"google.golang.org/protobuf/proto"
)

const victoryCrashExit = 37

type defeatWorld struct {
	idleWorld
	defeated bool
}

func (world *defeatWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	var frame netcode.Frame
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor})
	}
	if !world.defeated && len(input.Seats) == 0 && len(input.Players) == 2 {
		world.defeated = true
		defeat := netcode.WorldEvent{Kind: 1, Source: input.Players[0].Actor, Target: 100}
		frame.Events = []netcode.WorldEvent{defeat, defeat}
	}
	return frame, nil
}

type crashOnVictory struct {
	idleTransport
	incoming []netcode.TransportEvent
}

func (link *crashOnVictory) Read() (netcode.TransportEvent, bool, error) {
	if len(link.incoming) == 0 {
		return netcode.TransportEvent{}, false, nil
	}
	event := link.incoming[0]
	link.incoming = link.incoming[1:]
	return event, true, nil
}

func (*crashOnVictory) Send(_ netcode.Connection, data []byte, _ netcode.Delivery) (bool, error) {
	var packet wire.Packet
	if err := proto.Unmarshal(data, &packet); err != nil {
		return false, err
	}
	if events := packet.GetEvents().GetItems(); len(events) == 2 && events[0].Kind == 1 && events[0].Target == 100 {
		os.Exit(victoryCrashExit) // Test child only. Skip shutdown and reward flushing at the outbound boundary.
	}
	return true, nil
}

func TestMySQLPublishedVictorySurvivesProcessLoss(t *testing.T) {
	if roomName := os.Getenv("ASTRA_TEST_CRASH_ROOM"); roomName != "" {
		runVictoryCrashHost(t, roomName, strings.Split(os.Getenv("ASTRA_TEST_CRASH_SEATS"), ","))
		return
	}
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var characters []Character
	var ids []string
	for _, name := range []string{"甲", "乙"} {
		account, err := store.CreateAccount(ctx, strings.ToLower(rand.Text())+"@example.test", name, rand.Text(), Player)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, name, "vanguard", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		characters = append(characters, character)
		ids = append(ids, character.ID)
	}
	// Keep workers from concurrently running packages from completing payout
	// before we inspect the producer's crash boundary.
	hold, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	if err := lockCharacters(ctx, hold, ids); err != nil {
		t.Fatal(err)
	}
	roomName := "crash-" + rand.Text()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMySQLPublishedVictorySurvivesProcessLoss$", "-test.v")
	child.Env = append(os.Environ(), "ASTRA_TEST_CRASH_ROOM="+roomName, "ASTRA_TEST_CRASH_SEATS="+strings.Join(ids, ","))
	output, err := child.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != victoryCrashExit {
		t.Fatalf("room did not publish victory before process loss: %v\n%s", err, output)
	}
	t.Logf("%s", output)
	var pending, paid int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM reward_outbox WHERE result_id LIKE CONCAT(?, '/%')`, roomName).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM battle_results WHERE room_id = ?`, roomName).Scan(&paid); err != nil {
		t.Fatal(err)
	}
	if pending != 1 || paid != 0 {
		t.Fatalf("visible duplicated defeat had %d durable intents and %d payouts at process loss", pending, paid)
	}
	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	recovery, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_MYSQL_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer recovery.Close()
	worker := NewRewardQueue(recovery, DefaultRewardCommitTimeout)
	for range 2 {
		if err := worker.Flush(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, character := range characters {
		bag, err := recovery.Inventory(ctx, character.AccountID, character.ID)
		if err != nil || bag.Gold != 25 || len(bag.Items) != 1 || bag.Items[0] != (ItemStack{Key: "arena-medal", Quantity: 1}) {
			t.Fatalf("post-crash assets for %s: %+v, %v", character.ID, bag, err)
		}
	}
}

func runVictoryCrashHost(t *testing.T, name string, ids []string) {
	t.Helper()
	store := testStore(t)
	link := &crashOnVictory{}
	for i, id := range ids {
		connection := netcode.Connection(i + 1)
		join, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
			Version: netcode.ProtocolVersion, Room: name, Ticket: []byte(id),
		}}})
		if err != nil {
			t.Fatal(err)
		}
		link.incoming = append(link.incoming, netcode.TransportEvent{Connection: connection, Kind: netcode.Connected},
			netcode.TransportEvent{Connection: connection, Kind: netcode.Message, Data: join})
	}
	host, err := netcode.NewServer(link, netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	rewards := NewRewardQueue(store, DefaultRewardCommitTimeout)
	commit := rewards.OnDefeat("arena", 1, 100, 25, ItemStack{"arena-medal", 1})
	room, err := host.AddRoom(name, netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return &defeatWorld{}, nil },
		CommitEvents: func(ctx context.Context, events netcode.RoomEvents) error {
			start := time.Now()
			err := commit(ctx, events)
			fmt.Printf("two-player reward intent commit: %v\n", time.Since(start))
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	err = host.Run(ctx)
	t.Fatalf("host stopped before delivering victory: %v (room %v)", err, room.Err())
}

func TestMySQLGuardDropsCommitAsOneBatch(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, strings.ToLower(rand.Text())+"@example.test", "守卫", rand.Text(), Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "旅人", "vanguard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	queue := NewRewardQueue(store, DefaultRewardCommitTimeout)
	drop := exploration.Drop{Item: "ore", Quantity: 2, Experience: 4}
	commit := queue.OnGuardDefeat(1, drop)
	batch := netcode.RoomEvents{Room: "loot-" + rand.Text(), Epoch: 2, Tick: 3, OccurredAt: time.Now().UTC(),
		Members: []netcode.RoomMember{{Actor: 1, Principal: character.ID}, {Actor: 2, Principal: "absent-" + rand.Text()}},
		Events: []netcode.WorldEvent{{Kind: 1, Target: 100, Payload: exploration.DefeatPayload(exploration.Point{X: 5}, []netcode.ActorID{1})},
			{Kind: 1, Target: 101, Payload: exploration.DefeatPayload(exploration.Point{Z: 5}, []netcode.ActorID{1, 2})}}}
	check := func(want int) {
		t.Helper()
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM exploration_drops WHERE room_id = ?`, batch.Room).Scan(&count); err != nil || count != want {
			t.Fatalf("personal drops after batch: %d, want %d (%v)", count, want, err)
		}
	}
	if err := commit(ctx, batch); err == nil {
		t.Fatal("missing character accepted")
	}
	check(0)
	batch.Members = batch.Members[:1]
	for range 2 {
		if err := commit(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	check(2)
	drop.Quantity++
	if err := queue.OnGuardDefeat(1, drop)(ctx, batch); !errors.Is(err, ErrConflict) {
		t.Fatalf("already published conflicting drop: %v", err)
	}
	check(2)
}
