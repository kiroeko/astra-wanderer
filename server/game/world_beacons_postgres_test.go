package game

import (
	"database/sql"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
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
			return s.recordBeaconVisit(ctx, tx, saved.WorldID, mapKey, combat.BeaconVisit{Principal: character, Point: point},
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
		return touchWorldBeacon(ctx, tx, saved.WorldID, root, lookout, start.Add(2*time.Second), true)
	})
	check(root, lookout)
	visit(owner.ID, child, camp, 3)
	check(child, camp)
	visit(owner.ID, root, camp, 2)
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
		if len(worlds) != 1 || len(worlds[0].RevivalUnlocks) != 3 || !validArchivedWorldProgress(worlds[0], []string{owner.ID}) {
			t.Fatalf("invalid beacon data in the account archive: %+v", worlds)
		}
		for _, point := range worlds[0].RevivalUnlocks {
			if err := upsertWorldBeacon(ctx, tx, other.WorldID, point); err != nil {
				return err
			}
		}
		return nil
	})
	restored, err := readMainWorld(ctx, store.DB(), visitor.AccountID, other.WorldID)
	if err != nil || restored.RevivalMap != root || restored.RevivalPoint != lookout {
		t.Fatalf("account restore lost the latest scoped beacon: %+v (%v)", restored, err)
	}
}
