package game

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

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"google.golang.org/protobuf/proto"
)

const victoryCrashExit = 37

type defeatWorld struct {
	defeated bool
	guard    bool
}

func (*defeatWorld) TickRate() uint32                     { return 60 }
func (*defeatWorld) InitialFrame() (netcode.Frame, error) { return netcode.Frame{}, nil }
func (*defeatWorld) Close() error                         { return nil }

func (world *defeatWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	var frame netcode.Frame
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor})
	}
	if !world.defeated && len(input.Seats) == 0 && len(input.Players) == 2 {
		world.defeated = true
		defeat := netcode.WorldEvent{Kind: 1, Source: input.Players[0].Actor, Target: 100}
		if world.guard {
			defeat = exploration.GuardDefeatEvent(defeat, exploration.Point{X: 5}, input.Players[0].Actor,
				[]netcode.ActorID{input.Players[0].Actor, input.Players[1].Actor}, 1)
			frame.Events = []netcode.WorldEvent{defeat}
		} else {
			frame.Events = []netcode.WorldEvent{defeat, defeat}
		}
	}
	return frame, nil
}

type crashOnVictory struct {
	incoming []netcode.TransportEvent
}

func (*crashOnVictory) Pump() error                         { return nil }
func (*crashOnVictory) Disconnect(netcode.Connection, bool) {}
func (*crashOnVictory) Close() error                        { return nil }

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
	if events := packet.GetEvents().GetItems(); len(events) > 0 && events[0].Kind == 1 && events[0].Target == 100 {
		os.Exit(victoryCrashExit) // Test child only. Skip shutdown and reward flushing at the outbound boundary.
	}
	return true, nil
}

func TestPostgresPublishedVictorySurvivesProcessLoss(t *testing.T) {
	if roomName := os.Getenv("ASTRA_TEST_CRASH_ROOM"); roomName != "" {
		runDefeatCrashHost(t, roomName, strings.Split(os.Getenv("ASTRA_TEST_CRASH_SEATS"), ","), false)
		return
	}
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var characters []backend.Character
	var ids []string
	for _, name := range []string{"甲", "乙"} {
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: name, Password: rand.Text()}, backend.Player)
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
	hold, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	for _, id := range ids {
		var locked string
		if err := hold.QueryRowContext(ctx, "SELECT id FROM characters WHERE id = $1 FOR UPDATE", id).Scan(&locked); err != nil {
			t.Fatal(err)
		}
	}
	roomName := "crash-" + rand.Text()
	crashOnPublishedDefeat(t, ctx, roomName, ids)
	var pending, paid int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM reward_outbox WHERE result_id LIKE ($1 || '.%')`, roomName).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM room_reward_results WHERE room_id = $1 AND committed_at IS NOT NULL`, roomName).Scan(&paid); err != nil {
		t.Fatal(err)
	}
	if pending != 1 || paid != 0 {
		t.Fatalf("visible duplicated defeat had %d durable intents and %d payouts at process loss", pending, paid)
	}
	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	recovery, err := backend.OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer recovery.Close()
	worker := backend.NewRewardQueue(recovery, backend.DefaultRewardCommitTimeout)
	for range 2 {
		if err := worker.Flush(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, character := range characters {
		bag, err := recovery.Inventory(ctx, character.AccountID, character.ID)
		if err != nil || bag.Currencies[backend.GoldCurrency] != 25 || len(bag.Items) != 1 || bag.Items[0] != (backend.ItemStack{Key: "arena-medal", Quantity: 1}) {
			t.Fatalf("post-crash assets for %s: %+v, %v", character.ID, bag, err)
		}
		receipts, err := recovery.RewardReceipts(ctx, character.AccountID, character.ID)
		if err != nil || len(receipts) != 1 {
			t.Fatalf("expected one gameplay reward receipt for %s: %v %v", character.ID, receipts, err)
		}
		var source, notice string
		var wins int
		if err := recovery.DB().QueryRowContext(ctx, `SELECT l.source, n.kind, s.wins FROM asset_ledger l
			JOIN notifications n ON n.account_id = $1 AND n.event_key = CONCAT('reward/', l.receipt_id, '/', l.character_id)
			JOIN leaderboard_scores s ON s.character_id = l.character_id AND s.mode_key = $2 AND s.season_id = ''
			WHERE l.character_id = $3 AND l.receipt_id = $4`, character.AccountID, receipts[0].Mode, character.ID, receipts[0].ResultID).
			Scan(&source, &notice, &wins); err != nil || source != "battle" || notice != "battle_reward" || wins != 1 {
			t.Fatalf("replayed arena award: source=%q notification=%q wins=%d (%v)", source, notice, wins, err)
		}
	}
}

func TestPostgresPublishedGuardDropsSurviveProcessLoss(t *testing.T) {
	if roomName := os.Getenv("ASTRA_TEST_CRASH_ROOM"); roomName != "" {
		runDefeatCrashHost(t, roomName, strings.Split(os.Getenv("ASTRA_TEST_CRASH_SEATS"), ","), true)
		return
	}
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "守卫", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, name := range []string{"甲", "乙"} {
		character, err := store.CreateCharacter(ctx, account.ID, name, "vanguard", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, character.ID)
	}
	room := "crash-loot-" + rand.Text()
	crashOnPublishedDefeat(t, ctx, room, ids)
	for _, id := range ids {
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM exploration_drops
			WHERE room_id = $1 AND character_id = $2 AND item_key = 'ore' AND quantity = 2
			  AND position_x = 5 AND claimed_at IS NULL`, room, id).Scan(&count); err != nil || count != 1 {
			t.Fatalf("durable drops for %s after first published defeat: %d, want 1 (%v)", id, count, err)
		}
	}
}

func crashOnPublishedDefeat(t *testing.T, ctx context.Context, room string, ids []string) {
	t.Helper()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	child.Env = append(os.Environ(), "ASTRA_TEST_CRASH_ROOM="+room, "ASTRA_TEST_CRASH_SEATS="+strings.Join(ids, ","))
	output, err := child.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != victoryCrashExit {
		t.Fatalf("host did not reach the first outgoing defeat packet: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}

func runDefeatCrashHost(t *testing.T, name string, ids []string, guard bool) {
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
	rewards := backend.NewRewardQueue(store, backend.DefaultRewardCommitTimeout)
	commit := OnDefeat(rewards.SubmitRoomResult, "arena", 1, 100, 25, backend.ItemStack{Key: "arena-medal", Quantity: 1})
	if guard {
		commit = (&Service{Store: store}).synchronousGuardDefeat(1, exploration.Drop{Item: "ore", Quantity: 2})
	}
	room, err := host.AddRoom(name, netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return &defeatWorld{guard: guard}, nil },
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

func TestPostgresGuardDropsCommitAsOneBatch(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "守卫", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "旅人", "vanguard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: store}
	drop := exploration.Drop{Item: "ore", Quantity: 2}
	commit := service.synchronousGuardDefeat(1, drop)
	batch := netcode.RoomEvents{Room: "loot-" + rand.Text(), Epoch: 2, Tick: 3, OccurredAt: time.Now().UTC(),
		Members: []netcode.RoomMember{{Actor: 1, Principal: character.ID}, {Actor: 2, Principal: "absent-" + rand.Text()}},
		Events: []netcode.WorldEvent{
			exploration.GuardDefeatEvent(netcode.WorldEvent{Kind: 1, Target: 100}, exploration.Point{X: 5}, 1, []netcode.ActorID{1}, 1),
			exploration.GuardDefeatEvent(netcode.WorldEvent{Kind: 1, Target: 101}, exploration.Point{Z: 5}, 2, []netcode.ActorID{1, 2}, 1)}}
	check := func(want int) {
		t.Helper()
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM exploration_drops WHERE room_id = $1`, batch.Room).Scan(&count); err != nil || count != want {
			t.Fatalf("personal drops after batch: %d, want %d (%v)", count, want, err)
		}
	}
	if err := commit(ctx, batch); err != nil {
		t.Fatalf("a deleted recipient must not block the other recipients: %v", err)
	}
	check(2)
	batch.Members = batch.Members[:1]
	for range 2 {
		if err := commit(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	check(2)
	drop.Quantity++
	if err := service.synchronousGuardDefeat(1, drop)(ctx, batch); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("already published conflicting drop: %v", err)
	}
	check(2)

	// A partially replayed tick may add new keys after old drops were claimed.
	if _, err := store.DB().ExecContext(ctx, `UPDATE exploration_drops SET claimed_at=statement_timestamp(),
		level_after=1,experience_after=0 WHERE room_id=$1`, batch.Room); err != nil {
		t.Fatal(err)
	}
	defeat := func(target netcode.ActorID, x int32) netcode.WorldEvent {
		return exploration.GuardDefeatEvent(netcode.WorldEvent{Kind: 1, Target: target}, exploration.Point{X: x}, 1, []netcode.ActorID{1}, 1)
	}
	batch.Events = append(batch.Events, batch.Events[0], defeat(102, 6))
	if err := commit(ctx, batch); err != nil {
		t.Fatal(err)
	}
	check(3)
	var claimed int
	if err := store.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM exploration_drops WHERE room_id = $1 AND claimed_at IS NOT NULL", batch.Room).Scan(&claimed); err != nil || claimed != 2 {
		t.Fatalf("claimed drops after replay: %d, want 2 (%v)", claimed, err)
	}

	batch.Events = []netcode.WorldEvent{defeat(103, 1), defeat(103, 2)}
	if err := commit(ctx, batch); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("conflicting occurrences of a fresh key in one statement: %v", err)
	}
	check(3)

	// The same logical drop cannot change position within one defeat tick.
	batch.Events = nil
	for i := range exploration.MaxDropInsertRows {
		batch.Events = append(batch.Events, defeat(netcode.ActorID(1000+i), 1))
	}
	batch.Events = append(batch.Events, defeat(1000, 2))
	if err := commit(ctx, batch); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("cross-chunk conflict: %v", err)
	}
	check(3)
	batch.Events[exploration.MaxDropInsertRows] = defeat(1000+exploration.MaxDropInsertRows, 1)
	// The persistence worker can combine enough messages to need multiple
	// SQL statements. A constraint failure after the first statement must
	// leave no partial drops visible, so individual messages can be retried.
	resolved, err := (exploration.Layout{Drop: &drop}).ResolveGuardRewards(batch, 1)
	if err != nil {
		t.Fatal(err)
	}
	rows := pendingGuardDrops(resolved)
	rows[exploration.MaxDropInsertRows].ID = strings.Repeat("z", 65)
	if err := exploration.StageDrops(ctx, service.Store.DB(), rows); err == nil {
		t.Fatal("invalid drop ID in the second INSERT was accepted")
	}
	check(3)
	if err := commit(ctx, batch); err != nil {
		t.Fatal(err)
	}
	check(3 + exploration.MaxDropInsertRows + 1)

	// A retry racing the original write must observe the same committed drops.
	batch.Events = []netcode.WorldEvent{defeat(2000, 1), defeat(2001, 1)}
	start := make(chan struct{})
	outcomes := make(chan error, 4)
	for range cap(outcomes) {
		go func() {
			<-start
			outcomes <- commit(ctx, batch)
		}()
	}
	close(start)
	for range cap(outcomes) {
		if err := <-outcomes; err != nil {
			t.Fatalf("concurrent replay: %v", err)
		}
	}
	check(3 + exploration.MaxDropInsertRows + 1 + 2)
}

func TestPostgresGuardDropsReplayForDeletedCharacter(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "守卫", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "旅人", "vanguard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	deleted := rand.Text()
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO characters (id, account_id, name, template_key, save_data)
		VALUES ($1, $2, '离开的旅人', 'vanguard', '{}')`, deleted, account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, "DELETE FROM characters WHERE id = $1", deleted); err != nil {
		t.Fatal(err)
	}
	room := "loot-" + rand.Text()
	drops := []exploration.PendingDrop{
		{Loot: exploration.Loot{ID: rand.Text(), Item: backend.ItemStack{Key: "ore", Quantity: 2}}, Room: room, Character: character.ID, ExpiresAt: time.Now().Add(time.Hour)},
		{Loot: exploration.Loot{ID: rand.Text(), Item: backend.ItemStack{Key: "ore", Quantity: 2}}, Room: room, Character: deleted, ExpiresAt: time.Now().Add(time.Hour)},
	}
	service := &Service{Store: store}
	for range 2 {
		if err := exploration.StageDrops(ctx, service.Store.DB(), drops); err != nil {
			t.Fatal(err)
		}
	}
	var owner string
	if err := store.DB().QueryRowContext(ctx, "SELECT character_id FROM exploration_drops WHERE room_id = $1", room).Scan(&owner); err != nil || owner != character.ID {
		t.Fatalf("surviving player drop: %q (%v)", owner, err)
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM exploration_drops WHERE room_id = $1", room).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected exactly one surviving drop: %d (%v)", count, err)
	}
}

// Synchronous PostgreSQL baseline for the original crash tests and load comparison.
func (s *Service) synchronousGuardDefeat(defeated uint32, drop exploration.Drop) func(context.Context, netcode.RoomEvents) error {
	layout := exploration.Layout{Drop: &drop}
	return func(ctx context.Context, batch netcode.RoomEvents) error {
		rewards, err := layout.ResolveGuardRewards(batch, defeated)
		if errors.Is(err, exploration.ErrDropConflict) {
			return backend.ErrConflict
		}
		if err != nil || len(rewards.Drops) == 0 {
			return err
		}
		pending := pendingGuardDrops(rewards)
		return backend.CommitIdempotent(ctx, backend.DefaultRewardCommitTimeout, func(ctx context.Context) error { return exploration.StageDrops(ctx, s.Store.DB(), pending) })
	}
}
