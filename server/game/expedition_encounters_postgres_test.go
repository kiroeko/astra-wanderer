package game

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestPostgresCriticalEncounterCompletionAndWorldScopedRewards(t *testing.T) {
	store := testStore(t)
	service := &Service{Store: store}
	ctx := t.Context()
	newPlayer := func() (backend.Account, backend.Character) {
		t.Helper()
		account, err := store.CreateAccount(ctx, strings.ToLower(rand.Text())+"@example.test", "旅人", rand.Text(), backend.Player)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, "旅人", "vanguard", []byte(`{"level":1}`))
		if err != nil {
			t.Fatal(err)
		}
		return account, character
	}
	account, player := newPlayer()
	other, second := newPlayer()
	world, otherWorld := rand.Text(), rand.Text()
	const mapKey, encounterKey = "ruins", "warden"
	large := strings.Repeat("x", netcode.MaxWorldStateBytes-20)
	for _, row := range []struct {
		id, owner, note string
	}{{world, account.ID, large}, {otherWorld, other.ID, "other"}} {
		if _, err := store.DB().ExecContext(ctx, `INSERT INTO world_states
			(id,owner_id,mode_key,format_version,state_data,personal)
			VALUES ($1,$2,$3,1,jsonb_build_object('note',$4::text),true)`, row.id, row.owner, mapKey, row.note); err != nil {
			t.Fatal(err)
		}
	}
	room, replacement := rand.Text(), rand.Text()
	const defeat, guard = 4, netcode.ActorID(200)
	position := exploration.Point{X: 300, Z: 500}
	rule := exploration.Drop{Item: "ore", Quantity: 2, Experience: 7}
	batch := netcode.RoomEvents{Room: room, Epoch: math.MaxUint64, Tick: 10, OccurredAt: time.Now().UTC().Add(-24 * time.Hour),
		Members: []netcode.RoomMember{{Actor: 1, Principal: player.ID}, {Actor: 2, Principal: second.ID}},
		Events:  []netcode.WorldEvent{exploration.GuardDefeatEvent(netcode.WorldEvent{Kind: defeat, Target: guard}, position, []netcode.ActorID{1})}}
	commit := func(batch netcode.RoomEvents) error {
		t.Helper()
		result, err := resolveCriticalEncounter(world, mapKey, encounterKey, defeat, rule, batch)
		if err != nil {
			t.Fatal(err)
		}
		_, err = backend.InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
			saved, err := lockCriticalWorld(ctx, tx, world)
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, commitCriticalEncounters(ctx, tx, world, mapKey, batch, []encounterResult{result}, saved)
		})
		return err
	}
	counts := func(want int) {
		t.Helper()
		var receipts, drops int
		err := store.DB().QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM exploration_encounter_completions WHERE world_id=$1),
			(SELECT count(*) FROM exploration_drops WHERE world_id=$1)`, world).Scan(&receipts, &drops)
		if err != nil || receipts != want || drops != want {
			t.Fatalf("want %d receipt and drop rows; got %d receipts and %d drops: %v", want, receipts, drops, err)
		}
	}
	if err := commit(batch); !errors.Is(err, backend.ErrInvalid) {
		t.Fatalf("oversize projection must fail the whole settlement: %v", err)
	}
	counts(0)
	if _, err := store.DB().ExecContext(ctx, `UPDATE world_states SET state_data='{"objects":{},"note":"keep"}'
		WHERE id=$1`, world); err != nil {
		t.Fatal(err)
	}
	if err := commit(batch); err != nil {
		t.Fatal(err)
	}
	counts(1)

	retry := batch
	retry.Room, retry.Epoch, retry.Tick = replacement, 2, 20
	retry.Events = []netcode.WorldEvent{exploration.GuardDefeatEvent(netcode.WorldEvent{Kind: defeat, Target: guard}, position, []netcode.ActorID{2})}
	if err := commit(retry); err != nil {
		t.Fatal(err)
	}
	counts(1)

	var source, epoch string
	if err := store.DB().QueryRowContext(ctx, `SELECT source_room_id,source_epoch::text FROM exploration_encounter_completions
		WHERE world_id=$1 AND map_key=$2 AND encounter_key=$3`, world, mapKey, encounterKey).Scan(&source, &epoch); err != nil ||
		source != room || epoch != "18446744073709551615" {
		t.Fatalf("replacement changed canonical defeat (%s, %s): %v", source, epoch, err)
	}
	var state []byte
	var revision uint64
	if err := store.DB().QueryRowContext(ctx, `SELECT state_data,revision FROM world_states WHERE id=$1`, world).Scan(&state, &revision); err != nil {
		t.Fatal(err)
	}
	layout := exploration.Layout{Key: mapKey, CriticalEncounters: []exploration.CriticalEncounter{{Key: encounterKey, Guard: 1}}}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(state, &fields); err != nil {
		t.Fatal(err)
	}
	marked, err := layout.CompletedEncounterGuards(state)
	if err != nil || revision != 2 || !marked[1] || string(fields["note"]) != `"keep"` || string(fields["objects"]) != `{}` {
		t.Fatalf("unexpected saved completion at revision %d: %s: %v", revision, state, err)
	}

	place := lootLocation{room: replacement, mapKey: mapKey, worldID: otherWorld, localLive: func(string) bool { return false }}
	grid := netcode.RecordGrid{CellSize: 4000, Radius: 1}
	actor := combat.WithView(netcode.ActorState{ID: 1, X: position.X, Z: position.Z}, &combat.View{Health: 100})
	result, err := resolveCriticalEncounter(world, mapKey, encounterKey, defeat, rule, batch)
	if err != nil || len(result.drops) != 1 {
		t.Fatalf("resolve original drop: %+v, %v", result, err)
	}
	id := result.drops[0].ID
	pickUpInWorld := func() (PickupReceipt, error) {
		return backend.InTx(ctx, store, func(tx *sql.Tx) (PickupReceipt, error) {
			return claimNearbyLoot(ctx, tx, place, account.ID, player.ID, id, actor, grid)
		})
	}
	status, err := service.nearbyLoot(ctx, place, player, actor, grid)
	if err != nil || len(status.Drops) != 0 {
		t.Fatalf("loot leaked between two personal worlds: %+v, %v", status, err)
	}
	if _, err := pickUpInWorld(); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("a different world can settle the same drop: %v", err)
	}
	place.worldID = world
	status, err = service.nearbyLoot(ctx, place, player, actor, grid)
	if err != nil || len(status.Drops) != 1 || status.Drops[0].ID != id {
		t.Fatalf("unclaimed award did not carry to replacement after 24 hours: %+v, %v", status, err)
	}
	caller := backend.Identity{Account: account}
	if _, err := service.pickUp(ctx, place, caller, player.ID, id, actor, grid); !errors.Is(err, backend.ErrForbidden) {
		t.Fatalf("pickup without a live personal visit was accepted: %v", err)
	}
	for range 2 {
		receipt, err := pickUpInWorld()
		if err != nil || receipt.ID != id || receipt.Progress.Experience != rule.Experience {
			t.Fatalf("reward did not settle exactly once: %+v, %v", receipt, err)
		}
	}
}
