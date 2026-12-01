package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresOrdinaryGuardRefreshCommitsWithDrops(t *testing.T) {
	store := testStore(t)
	service, owner, save := progressionFixture(t, store)
	ctx := t.Context()
	layout := service.layouts[save.WorldMode]
	const defeated = 4
	const guard = netcode.ActorID(1 << 31)
	source := directory.PersonalResultSource{World: save.WorldID, Room: rand.Text(), Host: "testhost", Mode: layout.Key}
	var message outbox.Message
	commit := PersonalExpeditionResults(source, func(_ context.Context, staged outbox.Message) error {
		message = staged
		return nil
	}, defeated, guard, layout, true)
	death := time.Now().UTC().Truncate(time.Microsecond)
	batch := netcode.RoomEvents{Room: source.Room, Epoch: 1, Tick: 10, OccurredAt: death,
		Members: []netcode.RoomMember{{Actor: 1, Principal: owner.ID}},
		Events: []netcode.WorldEvent{exploration.GuardDefeatEvent(netcode.WorldEvent{Kind: defeated, Target: guard},
			layout.Guards[0], []netcode.ActorID{1})}}
	if err := commit(ctx, batch); err != nil || message.Kind != PersonalExpeditionOrderedResultKind {
		t.Fatalf("the cooldown and the award must enter the ordered result path: %v, %s", err, message.Kind)
	}
	var result personalExpeditionResult
	if err := json.Unmarshal(message.Payload, &result); err != nil || len(result.Ordinary.Drops) != 1 || len(result.Refreshes) != 1 {
		t.Fatalf("unexpected combat outcome: %+v, %v", result, err)
	}
	rejected := message
	result.Ordinary.Drops[0].Reward.Item = strings.Repeat("x", 65)
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	rejected.Payload = payload
	if err := service.PersistPersonalExpeditionResult(ctx, rejected); err == nil {
		t.Fatal("a failed drop was accepted")
	}
	var refreshes int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM exploration_guard_refreshes WHERE world_id=$1`, save.WorldID).
		Scan(&refreshes); err != nil || refreshes != 0 {
		t.Fatalf("a failed result left a cooldown: %d, %v", refreshes, err)
	}
	for range 2 {
		if err := service.PersistPersonalExpeditionResult(ctx, message); err != nil {
			t.Fatal(err)
		}
	}
	var dropped int
	var readyAt time.Time
	err = store.DB().QueryRowContext(ctx, `SELECT f.ready_at,
		(SELECT count(*) FROM exploration_drops WHERE room_id=$2 AND world_id=$1)
		FROM exploration_guard_refreshes f WHERE f.world_id=$1 AND f.map_key=$3 AND f.spawn_key=$4`,
		save.WorldID, source.Room, source.Mode, layout.GuardSpawnKeys[0]).Scan(&readyAt, &dropped)
	expected := death.Add(time.Duration(layout.OrdinaryGuardRespawnSeconds) * time.Second)
	if err != nil || !readyAt.Equal(expected) || dropped != 1 {
		t.Fatalf("the re-delivered result changed the cooldown or the award: %v, %d, %v", readyAt, dropped, err)
	}
}

func TestPostgresPersonalResultAcceptsDuringSlowStoreAndPreservesDecline(t *testing.T) {
	store := testStore(t)
	service := &Service{Store: store}
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	owner, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "房主", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	visitor, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "访客", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, visitor.ID, "旅人", "vanguard", []byte(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	const mapKey, kind, guard = "forest", 4, netcode.ActorID(201)
	source := directory.PersonalResultSource{World: rand.Text(), Room: rand.Text(), Host: "testhost", Mode: mapKey}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO world_states (id,owner_id,mode_key,format_version,state_data,personal)
		VALUES ($1,$2,$3,1,'{}'::jsonb,true)`, source.World, owner.ID, mapKey); err != nil {
		t.Fatal(err)
	}
	grant := func() {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, `INSERT INTO personal_world_visitors (world_id,account_id,can_edit)
			VALUES ($1,$2,false)`, source.World, visitor.ID); err != nil {
			t.Fatal(err)
		}
	}
	grant()
	drop := exploration.Drop{Item: "ore", Quantity: 2, Experience: 7}
	layout := exploration.Layout{Key: mapKey, Drop: &drop}
	batch := netcode.RoomEvents{Room: source.Room, Epoch: math.MaxUint64, Tick: 11, OccurredAt: time.Now().UTC(),
		Members: []netcode.RoomMember{{Actor: 1, Principal: character.ID}},
		Events: []netcode.WorldEvent{exploration.GuardDefeatEvent(netcode.WorldEvent{Kind: kind, Target: guard},
			exploration.Point{X: 300, Z: 500}, []netcode.ActorID{1})}}
	ordinary := batch
	ordinary.Events = nil
	critical, err := resolveCriticalEncounter(source.World, "first-guard", kind, &layout, batch)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := outbox.Open(filepath.Join(t.TempDir(), "test-effects.db"),
		map[string]outbox.Handler{PersonalExpeditionOrderedResultKind: service.PersistPersonalExpeditionResult}, 150*time.Millisecond, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	locked, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback()
	if _, err := worlds.LockPersonalTx(ctx, locked, source.World); err != nil {
		t.Fatal(err)
	}
	stageCtx, cancel := context.WithTimeout(ctx, time.Second)
	err = stagePersonalResult(stageCtx, journal.Submit, source, &layout, kind, ordinary, []encounterResult{critical}, nil)
	cancel()
	if err != nil || !journal.PendingScope(source.Room) {
		t.Fatalf("combat loop must accept the result while the durable world row is locked: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Second); journal.Stats().LastError == ""; {
		if time.Now().After(deadline) {
			t.Fatal("worker did not observe the locked store")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := locked.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := journal.WaitScope(ctx, source.Room); err != nil || journal.PendingScope(source.Room) {
		t.Fatalf("delivery did not clear after the store recovered: %v", err)
	}
	checkCount := func(table string, expected int) {
		t.Helper()
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM `+table+` WHERE world_id=$1`, source.World).Scan(&count); err != nil || count != expected {
			t.Fatalf("unexpected %s count %d, expected %d (%v)", table, count, expected, err)
		}
	}
	checkCount("exploration_encounter_completions", 1)
	actor := combat.WithView(netcode.ActorState{ID: 1, X: 300, Z: 500}, &combat.View{Health: 100})
	status, err := service.nearbyLoot(ctx, lootLocation{room: source.Room, worldID: source.World, mapKey: mapKey}, character.Profile, actor,
		netcode.RecordGrid{CellSize: 4000, Radius: 1})
	if err != nil || len(status.Drops) != 1 || status.Drops[0].SourceRoom != batch.Room ||
		status.Drops[0].RoomEpoch != batch.Epoch || status.Drops[0].DefeatTick != batch.Tick || status.Drops[0].GuardActor != guard {
		t.Fatalf("authoritative drop correlation changed: %+v (%v)", status.Drops, err)
	}
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM personal_world_visitors WHERE world_id=$1 AND account_id=$2`, source.World, visitor.ID); err != nil {
		t.Fatal(err)
	}
	batch.Tick++
	declined, err := resolveCriticalEncounter(source.World, "second-guard", kind, &layout, batch)
	if err != nil {
		t.Fatal(err)
	}
	rewards := exploration.GuardRewards{Room: batch.Room, MapKey: mapKey, WorldID: source.World,
		Epoch: batch.Epoch, Tick: batch.Tick, OccurredAt: batch.OccurredAt, ExpiresAt: batch.OccurredAt.Add(time.Minute)}
	result := personalExpeditionResult{Source: source, Ordinary: rewards, Critical: []encounterResult{declined}}
	verifyDecline := func() {
		t.Helper()
		denied, err := backend.InTx(ctx, store, func(tx *sql.Tx) ([]netcode.ActorID, error) { return service.persistExpeditionResult(ctx, tx, result) })
		if err != nil || !slices.Equal(denied, []netcode.ActorID{guard}) {
			t.Fatalf("revocation should request a retryable native correction: %v (%v)", denied, err)
		}
	}
	verifyDecline()
	grant()
	verifyDecline() // Re-granting access cannot change the previously committed decision.
	checkCount("exploration_encounter_declines", 1)
	checkCount("exploration_encounter_completions", 1)
	checkCount("exploration_drops", 1)

	// The room was retired while the journal waited on the database. A new
	// process can settle its published result without recreating its room row.
	batch.Tick++
	rewards.Tick = batch.Tick
	source.Incarnation, source.Recoverable = rand.Text(), true
	last, err := resolveCriticalEncounter(source.World, "retired-guard", kind, &layout, batch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO room_result_retirements
		(room_id, world_id, mode_key, host_id, holder_incarnation, room_epoch, through_tick)
		VALUES ($1, $2, $3, $4, $5, $6::numeric, $7)`, source.Room, source.World, source.Mode, source.Host,
		source.Incarnation, strconv.FormatUint(batch.Epoch, 10), batch.Tick); err != nil {
		t.Fatal(err)
	}
	result = personalExpeditionResult{Source: source, Ordinary: rewards, Critical: []encounterResult{last}}
	for range 2 {
		if denied, err := backend.InTx(ctx, store, func(tx *sql.Tx) ([]netcode.ActorID, error) { return service.persistExpeditionResult(ctx, tx, result) }); err != nil || len(denied) != 0 {
			t.Fatalf("publish retired encounter without a live room: %v (%v)", denied, err)
		}
	}
	checkCount("exploration_encounter_completions", 2)
	checkCount("exploration_drops", 2)
}

func TestPostgresRetiredWorldResultSkipsDepartingRecipient(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	createRecipient := func(name string) backend.Character {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: name, Password: rand.Text()}, backend.Player)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, name, "vanguard", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	active, departing := createRecipient("Active recipient"), createRecipient("Departing recipient")
	source := directory.PersonalResultSource{World: rand.Text(), Room: rand.Text(), Host: "testhost",
		Mode: "forest", Incarnation: rand.Text(), Recoverable: true}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO world_states (id,owner_id,mode_key,format_version,state_data,personal) VALUES ($1,$2,$3,1,'{}',true)`,
		source.World, active.AccountID, source.Mode)
	exec(`INSERT INTO room_result_retirements (room_id,world_id,mode_key,host_id,holder_incarnation,room_epoch,through_tick)
		VALUES ($1,$2,$3,$4,$5,2,10)`, source.Room, source.World, source.Mode, source.Host, source.Incarnation)
	// The tombstone is already committed when cleanup takes the character's write lock.
	exec(`UPDATE accounts SET deletion_requested_at=clock_timestamp() WHERE id=$1`, departing.AccountID)
	cleanup, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup.Rollback()
	if _, err := assets.LockCharacterTx(ctx, cleanup, departing.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	reward := exploration.Drop{Item: "ore", Quantity: 1}
	result := personalExpeditionResult{Source: source, Ordinary: exploration.GuardRewards{
		Room: source.Room, WorldID: source.World, MapKey: source.Mode, Epoch: 2, Tick: 10,
		OccurredAt: now, ExpiresAt: now.Add(time.Minute), Drops: []exploration.PersonalDrop{
			{ID: rand.Text(), Character: departing.ID, Reward: reward, Guard: 1},
			{ID: rand.Text(), Character: active.ID, Reward: reward, Guard: 1},
		},
	}}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: store}
	message := outbox.Message{Kind: PersonalExpeditionResultKind, Version: 1, Scope: source.Room, Payload: data}
	for range 2 {
		if err := service.PersistPersonalExpeditionResult(ctx, message); err != nil {
			t.Fatalf("retired result waited for the departing character: %v", err)
		}
	}
	var total, awarded int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE character_id=$2)
		FROM exploration_drops WHERE world_id=$1`, source.World, active.ID).Scan(&total, &awarded); err != nil || total != 1 || awarded != 1 {
		t.Fatalf("expected exactly one durable drop for the active recipient, total=%d awarded=%d (%v)", total, awarded, err)
	}
}

func TestPostgresCriticalEncounterCompletionAndWorldScopedRewards(t *testing.T) {
	store := testStore(t)
	service := &Service{Store: store}
	ctx := t.Context()
	newPlayer := func() (backend.Account, backend.Character) {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "旅人", Password: rand.Text()}, backend.Player)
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
		result, err := resolveCriticalEncounter(world, encounterKey, defeat, &exploration.Layout{Key: mapKey, Drop: &rule}, batch)
		if err != nil {
			t.Fatal(err)
		}
		deliver := personalExpeditionResult{
			Source: directory.PersonalResultSource{World: world, Room: batch.Room, Host: "testhost", Mode: mapKey},
			Ordinary: exploration.GuardRewards{Room: batch.Room, MapKey: mapKey, WorldID: world,
				Epoch: batch.Epoch, Tick: batch.Tick, OccurredAt: batch.OccurredAt, ExpiresAt: batch.OccurredAt.Add(time.Minute)},
			Critical: []encounterResult{result},
		}
		_, err = backend.InTx(ctx, store, func(tx *sql.Tx) ([]netcode.ActorID, error) {
			return service.persistExpeditionResult(ctx, tx, deliver)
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
	replaceProjection := func(data string) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, `UPDATE world_states SET state_data=$2::jsonb
			WHERE id=$1`, world, data); err != nil {
			t.Fatal(err)
		}
	}
	replaceProjection(`{"completed_encounters":{"ruins":["warden"]}}`)
	if err := commit(batch); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("projection without its completion receipt must fail: %v", err)
	}
	counts(0)
	replaceProjection(`{"objects":{},"note":"keep"}`)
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
	replaceProjection(`{"objects":{},"note":"keep"}`)
	retry.Tick++
	if err := commit(retry); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("receipt without its world projection must fail a retry: %v", err)
	}
	counts(1)
	var ordered int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM room_ordered_result_receipts WHERE world_id=$1`,
		world).Scan(&ordered); err != nil || ordered != 2 {
		t.Fatalf("inconsistent projection changed the ordered result receipts: %d (%v)", ordered, err)
	}
	current, err := worlds.Read(ctx, store.DB(), world)
	if err != nil || current.Revision != revision {
		t.Fatalf("inconsistent projection advanced the world revision: %+v (%v)", current, err)
	}
	replaceProjection(string(state))

	place := lootLocation{room: replacement, mapKey: mapKey, worldID: otherWorld, localLive: func(string) bool { return false }}
	grid := netcode.RecordGrid{CellSize: 4000, Radius: 1}
	actor := combat.WithView(netcode.ActorState{ID: 1, X: position.X, Z: position.Z}, &combat.View{Health: 100})
	result, err := resolveCriticalEncounter(world, encounterKey, defeat, &exploration.Layout{Key: mapKey, Drop: &rule}, batch)
	if err != nil || len(result.Rewards.Drops) != 1 {
		t.Fatalf("resolve original drop: %+v, %v", result, err)
	}
	id := result.Rewards.Drops[0].ID
	pickUpInWorld := func() (PickupReceipt, error) {
		return backend.InTx(ctx, store, func(tx *sql.Tx) (PickupReceipt, error) {
			profile, err := backend.LockCharacterInTx(ctx, tx, account.ID, player.ID)
			if err != nil {
				return PickupReceipt{}, err
			}
			return claimNearbyLoot(ctx, tx, place, profile.Profile, id, actor, grid, nil)
		})
	}
	status, err := service.nearbyLoot(ctx, place, player.Profile, actor, grid)
	if err != nil || len(status.Drops) != 0 {
		t.Fatalf("loot leaked between two personal worlds: %+v, %v", status, err)
	}
	if _, err := pickUpInWorld(); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("a different world can settle the same drop: %v", err)
	}
	place.worldID = world
	status, err = service.nearbyLoot(ctx, place, player.Profile, actor, grid)
	if err != nil || len(status.Drops) != 1 || status.Drops[0].ID != id {
		t.Fatalf("unclaimed award did not carry to replacement after 24 hours: %+v, %v", status, err)
	}
	if _, err := service.pickUp(ctx, place, id, actor, grid); !errors.Is(err, backend.ErrForbidden) {
		t.Fatalf("pickup without a live personal visit was accepted: %v", err)
	}
	for range 2 {
		receipt, err := pickUpInWorld()
		if err != nil || receipt.ID != id || receipt.Experience != 0 || receipt.Progress.Experience != 0 {
			t.Fatalf("defeat reward did not settle without character experience: %+v, %v", receipt, err)
		}
	}
}
