package game

import (
	"database/sql"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresWorldBeaconsUseAuthoritativeVisitOrder(t *testing.T) {
	store := testStore(t)
	s, owner, saved := progressionFixture(t, store)
	_, visitor, other := progressionFixture(t, store)
	ctx := t.Context()
	const root, child, camp, lookout = "expedition", "forest-chamber", "camp", "southern-lookout"
	catalog := *s.layouts[child]
	catalog.RevivalPoints = []exploration.RevivalPoint{{Key: camp, Automatic: true}}
	s.layouts[child] = &catalog
	write := func(run func(tx *sql.Tx) error) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, run(tx)
		}); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now().UTC().Truncate(time.Second)
	visit := func(character, mapKey, point string, seconds int) {
		t.Helper()
		write(func(tx *sql.Tx) error {
			world, err := worlds.ReadPersonal(ctx, tx, saved.WorldID)
			if err != nil {
				return err
			}
			return s.landings().RecordBeaconVisitTx(ctx, tx, world, mapKey, combat.BeaconVisit{Principal: character, Point: point},
				start.Add(time.Duration(seconds)*time.Second))
		})
	}
	check := func(wantMap, wantPoint string) {
		t.Helper()
		save, err := readPlayerSave(ctx, store.DB(), owner.AccountID)
		if err != nil || save.RevivalMap != wantMap || save.RevivalPoint != wantPoint {
			t.Fatalf("last recorded point %s/%s, want %s/%s (%v)", save.RevivalMap, save.RevivalPoint, wantMap, wantPoint, err)
		}
	}
	visit(owner.ID, root, lookout, 0)
	check("", "")
	visit(owner.ID, root, camp, 1)
	check(root, camp)
	write(func(tx *sql.Tx) error {
		world, err := worlds.LockPersonalTx(ctx, tx, saved.WorldID)
		if err != nil {
			return err
		}
		at := start.Add(2 * time.Second)
		data, err := exploration.UnlockRevivalPoint(world.Data, root, lookout, at)
		if err != nil {
			return err
		}
		if _, err := worlds.SaveTx(ctx, tx, world, data); err != nil {
			return err
		}
		return scene.RecordBeaconUseTx(ctx, tx, world.ID, owner.AccountID, scene.BeaconVisit{Map: root, Point: lookout, VisitedAt: at})
	})
	check(root, lookout)
	visit(owner.ID, child, camp, 3)
	check(child, camp)
	visit(owner.ID, root, camp, 2)
	write(func(tx *sql.Tx) error {
		world, err := scene.ReadMainWorld(ctx, tx, owner.AccountID, saved.WorldID)
		if err != nil {
			return err
		}
		target, err := s.worldRevivalDestination(ctx, tx, visitor.AccountID, owner.AccountID, world)
		if err != nil || target.mapKey != root || target.point.Key != lookout {
			t.Fatalf("visitor without a visit did not use the last manual unlock: %+v (%v)", target, err)
		}
		return nil
	})
	visit(visitor.ID, child, camp, 2)
	write(func(tx *sql.Tx) error {
		world, err := scene.ReadMainWorld(ctx, tx, owner.AccountID, saved.WorldID)
		if err != nil {
			return err
		}
		target, err := s.worldRevivalDestination(ctx, tx, visitor.AccountID, owner.AccountID, world)
		if err != nil || target.mapKey != child || target.point.Key != camp {
			t.Fatalf("visitor's personal beacon did not take precedence: %+v (%v)", target, err)
		}
		return nil
	})
	visit(visitor.ID, root, lookout, 5)
	check(child, camp)
	visit(owner.ID, root, lookout, 4)
	check(root, lookout)

	write(func(tx *sql.Tx) error {
		rows, bytes := 8, 16<<10
		worlds, err := exportAccountWorlds(ctx, tx, owner.AccountID, &rows, &bytes)
		if err != nil {
			return err
		}
		if len(worlds) != 1 || len(worlds[0].RevivalVisits) != 3 || !validArchivedWorldProgress(worlds[0], []string{owner.ID}) {
			t.Fatalf("invalid beacon data in the account archive: %+v", worlds)
		}
		for _, point := range worlds[0].RevivalVisits {
			if err := scene.RecordBeaconUseTx(ctx, tx, other.WorldID, visitor.AccountID, point); err != nil {
				return err
			}
		}
		return nil
	})
	restored, err := scene.ReadMainWorld(ctx, store.DB(), visitor.AccountID, other.WorldID)
	if err != nil || restored.RevivalMap != root || restored.RevivalPoint != lookout {
		t.Fatalf("account restore lost the latest scoped beacon: %+v (%v)", restored, err)
	}
}
