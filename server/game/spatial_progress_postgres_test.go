package game

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresSpatialSafeReturnUsesAuthorityXYZ(t *testing.T) {
	store := testStore(t)
	service, player, _ := progressionFixture(t, store)
	ctx := t.Context()
	safe := spatial.Point{X: -16_700, Y: 3200, Z: -250}
	layout := service.layouts["skyway"]
	layout.SpatialCampaign = true
	bounds := spatial.Between(safe.Add(spatial.Point{X: -100, Y: -100, Z: -100}), safe.Add(spatial.Point{X: 100, Y: 100, Z: 100}))
	layout.SpatialSafeReturns = []spatial.Box{bounds}
	saved, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (worlds.Snapshot, error) {
		return scene.UnlockMainWorldTx(ctx, tx, player.AccountID, layout.Key, scene.MapStart(layout))
	})
	if err != nil {
		t.Fatal(err)
	}
	room := directory.RoomView{ID: "spatial-progress", Owner: player.AccountID, WorldID: saved.ID,
		CreateRoom: directory.CreateRoom{Mode: layout.Key, Personal: true}}
	actor := combat.WithView(netcode.ActorState{ID: 1, X: safe.X, Y: safe.Y, Z: safe.Z}, &combat.View{Health: 90, MaxHealth: 200})
	_, err = postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if err := service.SavePlayerActor(ctx, tx, room, player, actor, false); err != nil {
			return struct{}{}, err
		}
		actor.Y = 0
		if err := service.SavePlayerActor(ctx, tx, room, player, actor, false); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `UPDATE player_saves SET away=TRUE WHERE account_id=$1`, player.AccountID)
		return struct{}{}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	restored, err := service.restorePlayerActor(ctx, room, player, []byte(`{"spawn":{"x":-15000,"z":0},"spawn_y":1500}`))
	var profile combat.PlayerProfile
	if err != nil || json.Unmarshal(restored, &profile) != nil || profile.Spawn == nil ||
		(spatial.Point{X: profile.Spawn.X, Y: profile.SpawnY, Z: profile.Spawn.Z}) != safe || profile.Health == nil || *profile.Health != 90 {
		t.Fatalf("temporary return did not restore the last safe XYZ and health: %s (%v)", restored, err)
	}
	layout.SpatialSafeReturns = nil
	profile = combat.PlayerProfile{}
	restored, err = service.restorePlayerActor(ctx, room, player, []byte(`{"spawn":{"x":-15000,"z":0},"spawn_y":1500}`))
	if err != nil || json.Unmarshal(restored, &profile) != nil || profile.Spawn == nil ||
		(spatial.Point{X: profile.Spawn.X, Y: profile.SpawnY, Z: profile.Spawn.Z}) != safe {
		t.Fatalf("an unchanged safe coordinate was discarded: %s (%v)", restored, err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE player_world_safe_points SET x=100000000
		WHERE world_id=$1 AND account_id=$2`, saved.ID, player.AccountID); err != nil {
		t.Fatal(err)
	}
	profile = combat.PlayerProfile{}
	restored, err = service.restorePlayerActor(ctx, room, player, []byte(`{"spawn":{"x":-15000,"z":0},"spawn_y":1500}`))
	if err != nil || json.Unmarshal(restored, &profile) != nil || profile.Spawn == nil ||
		(spatial.Point{X: profile.Spawn.X, Y: profile.SpawnY, Z: profile.Spawn.Z}) != layout.Spatial.Camp {
		t.Fatalf("an out-of-bounds safe point did not fall back to camp: %s (%v)", restored, err)
	}
}

func TestPostgresFormationCheckpointFencesAnOlderLineup(t *testing.T) {
	store := testStore(t)
	service, player, save := progressionFixture(t, store)
	ctx := t.Context()
	alt, err := store.CreateCharacter(ctx, player.AccountID, "Second formation member", player.Template, player.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	first, err := formations.Read(ctx, store.DB(), player.AccountID, "")
	if err != nil {
		t.Fatal(err)
	}
	var revision uint64
	target, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (formations.Preset, error) {
		if err := formations.LockSaveTx(ctx, tx, player.AccountID); err != nil {
			return formations.Preset{}, err
		}
		var err error
		revision, err = formations.ReserveRevisionTx(ctx, tx)
		if err != nil {
			return formations.Preset{}, err
		}
		return formations.SaveTx(ctx, tx, player.AccountID, formations.Preset{Name: "Second", Characters: []string{alt.ID}})
	})
	if err != nil {
		t.Fatal(err)
	}
	room := directory.RoomView{ID: "formation-progress", Owner: player.AccountID, WorldID: save.WorldID,
		CreateRoom: directory.CreateRoom{Mode: save.WorldMode, Personal: true}}
	checkpoint := func(progress combat.FormationProgress, health int32) error {
		t.Helper()
		payload, err := json.Marshal(progress)
		if err != nil {
			t.Fatal(err)
		}
		actor := combat.WithView(netcode.ActorState{ID: 1 << 30, ControlledBy: 1, SeatData: payload},
			&combat.View{Health: health, MaxHealth: 200, CharacterId: progress.Active})
		_, err = postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, service.SavePlayerActor(ctx, tx, room, player, actor, false)
		})
		return err
	}
	progress := combat.FormationProgress{ID: target.ID, Revision: revision, Active: alt.ID, Slots: []string{alt.ID, player.ID},
		Health: map[string]int32{alt.ID: 130, player.ID: 47}}
	if err := checkpoint(progress, 130); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("a checkpoint wrote a lineup before its commit: %v", err)
	}
	target.Characters = progress.Slots
	_, err = postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if err := formations.LockSaveTx(ctx, tx, player.AccountID); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, formations.CommitRoomEditTx(ctx, tx, player.AccountID, target, progress.Active, revision)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkpoint(progress, 130); err != nil {
		t.Fatal(err)
	}
	if err := checkpoint(combat.FormationProgress{ID: first.ID, Active: player.ID, Slots: first.Characters,
		Health: map[string]int32{player.ID: 200}}, 200); err != nil {
		t.Fatal(err)
	}
	formation, err := formations.Read(ctx, store.DB(), player.AccountID, "")
	if err != nil || formation.ID != target.ID || !slices.Equal(formation.Characters, []string{alt.ID, player.ID}) {
		t.Fatalf("an older checkpoint overwrote the accepted lineup: %+v (%v)", formation, err)
	}
	health, err := combat.ReadHealth(ctx, store.DB(), player.AccountID, player.ID)
	if err != nil || health == nil || *health != 47 {
		t.Fatalf("an older checkpoint overwrote the accepted vitals: %v", err)
	}
}
