package game

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresPickupIntentBindsCanonicalDefeatAndSettlesOnce(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	service := &Service{Store: store}
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "旅人", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	player, err := store.CreateCharacter(ctx, account.ID, "旅人", "vanguard", []byte(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	room, request, session := rand.Text(), rand.Text(), rand.Text()
	const epoch = 19
	place := lootLocation{room: room, epoch: epoch, mapKey: "forest"}
	layout := exploration.Layout{Key: place.mapKey, Name: "Forest", Capacity: 2, DetectionRange: 100,
		Bounds: exploration.Rect{Min: exploration.Point{X: -1000, Z: -1000}, Max: exploration.Point{X: 1000, Z: 1000}},
		Guards: []exploration.Point{{X: 15}},
		WorldObjects: []exploration.WorldObject{{Key: "gate", Name: "Gate", Position: exploration.Point{X: -80}, Radius: 100,
			OpensDoor: &exploration.Rect{Min: exploration.Point{X: 20, Z: -30}, Max: exploration.Point{X: 25, Z: 30}}}},
	}
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	var opened map[string]bool
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO exploration_pickup_intents (character_id, request_id, session_id, room_id,
		room_epoch, guard_actor, after_tick, observed_tick, first_tick, last_tick, position_x, position_z, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,90,100,100,100,0,0,statement_timestamp()+INTERVAL '1 minute')`,
		player.ID, request, session, room, epoch, combat.FirstGuardActor); err != nil {
		t.Fatal(err)
	}
	drop := func(guard netcode.ActorID, defeatTick netcode.Tick) pendingDrop {
		return pendingDrop{Loot: Loot{ID: rand.Text(), Position: exploration.Point{X: 40}, SourceRoom: room,
			RoomEpoch: epoch, GuardActor: guard, DefeatTick: defeatTick,
			Item: backend.ItemStack{Key: "intent-ore", Quantity: 2}, Experience: 71},
			room: room, mapKey: place.mapKey, character: player.ID, expiresAt: time.Now().UTC().Add(lootLifetime)}
	}
	redeem := func(session string, roomEpoch uint64) (pickupIntentResolution, error) {
		return backend.InTx(ctx, store, func(tx *sql.Tx) (pickupIntentResolution, error) {
			profile, err := backend.LockCharacterInTx(ctx, tx, account.ID, player.ID)
			if err != nil {
				return pickupIntentResolution{}, err
			}
			return redeemPickupIntent(ctx, tx, place, profile.Profile, request, session, roomEpoch, netcode.RecordGrid{CellSize: 4000, Radius: 1},
				func(from, to exploration.Point) bool { return catalog.InteractionSegmentClear(from, to, opened) })
		})
	}
	wrongEpoch := drop(combat.FirstGuardActor, 100)
	wrongEpoch.RoomEpoch++
	if err := service.stageDrops(ctx, []pendingDrop{wrongEpoch, drop(combat.FirstGuardActor, 101), drop(combat.FirstGuardActor+1, 100)}); err != nil {
		t.Fatal(err)
	}
	if out, err := redeem(session, epoch); err != nil || out.Receipt != nil {
		t.Fatalf("unrelated rewards must leave the intent pending: %+v, %v", out, err)
	}
	correct := drop(combat.FirstGuardActor, 100)
	if err := service.stageDrops(ctx, []pendingDrop{correct}); err != nil {
		t.Fatal(err)
	}
	if _, err := redeem(rand.Text(), epoch); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("a different login session used the intent: %v", err)
	}
	if _, err := redeem(session, epoch+1); !errors.Is(err, backend.ErrNotFound) {
		t.Fatalf("a different room epoch used the intent: %v", err)
	}
	if _, err := redeem(session, epoch); !errors.Is(err, errInteractionOutOfRange) {
		t.Fatalf("canonical drop had moved behind a closed gate within pickup radius: %v", err)
	}
	opened = map[string]bool{"gate": true}
	for range 2 {
		out, err := redeem(session, epoch)
		if err != nil || out.Receipt == nil || out.Receipt.ID != correct.ID || out.Receipt.Progress.Experience != correct.Experience {
			t.Fatalf("canonical settlement or idempotent retry failed: %+v, %v", out, err)
		}
	}
	var entries int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM asset_ledger WHERE character_id = $1 AND source = 'loot'`, player.ID).
		Scan(&entries); err != nil || entries != 1 {
		t.Fatalf("expected one authoritative grant across retries: %d, %v", entries, err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE exploration_pickup_intents SET expires_at = statement_timestamp() WHERE character_id = $1`, player.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := redeem(session, epoch); !errors.Is(err, errPickupIntentExpired) {
		t.Fatalf("expired intent unexpectedly usable: %v", err)
	}
}
