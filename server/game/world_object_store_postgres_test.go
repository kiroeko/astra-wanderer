package game

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresWorldMechanismsScaleAndProjectByMap(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	_, _, save := progressionFixture(t, store)
	main := exploration.Layout{Key: save.WorldMode}
	const count = 3_200
	states := make([]exploration.MechanismSnapshot, 0, count+1)
	instant := time.Now().UTC()
	for i := range count {
		key := fmt.Sprintf("region-mechanism-%05d", i)
		main.WorldObjects = append(main.WorldObjects, exploration.WorldObject{Key: key})
		states = append(states, exploration.MechanismSnapshot{Map: main.Key, Object: key, ActivatedAt: instant})
	}
	other := exploration.Layout{Key: "world-annex", WorldObjects: main.WorldObjects[:2]}
	states = append(states, exploration.MechanismSnapshot{Map: other.Key, Object: states[1].Object, ActivatedAt: instant})
	before, err := worlds.ReadPersonal(ctx, store.DB(), save.WorldID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (worlds.Snapshot, error) {
		saved, err := worlds.LockPersonalTx(ctx, tx, save.WorldID)
		if err != nil {
			return saved, err
		}
		changed, err := exploration.RestoreMechanismsTx(ctx, tx, saved, states)
		if err != nil || !changed {
			t.Fatalf("could not load mechanism rows: %t (%v)", changed, err)
		}
		return worlds.SaveTx(ctx, tx, saved, saved.Data)
	}); err != nil {
		t.Fatal(err)
	}
	after, err := worlds.ReadPersonal(ctx, store.DB(), save.WorldID)
	if err != nil || string(after.Data) != string(before.Data) || after.Revision != before.Revision+1 {
		t.Fatalf("wrong world revision or metadata: %+v (%v)", after, err)
	}
	check := func(saved worlds.Snapshot, layout exploration.Layout, want int) map[string]bool {
		t.Helper()
		projection, err := exploration.ProjectWorldMechanisms(ctx, store.DB(), saved, &layout)
		if err != nil || len(projection) >= 1024 {
			t.Fatalf("map projection (%d bytes): %v", len(projection), err)
		}
		active, err := layout.OpenMechanisms(projection)
		if err != nil || len(active) != want {
			t.Fatalf("map %s revision %d has %d mechanisms, want %d (%v)", layout.Key, saved.Revision, len(active), want, err)
		}
		return active
	}
	if _, err := exploration.ProjectWorldMechanisms(ctx, store.DB(), before, &main); !errors.Is(err, worlds.ErrProjectionSuperseded) {
		t.Fatalf("attempt to project an obsolete world revision returned %v", err)
	}
	check(after, main, count)
	if active := check(after, other, 1); !active[states[1].Object] {
		t.Fatalf("annex received a different map's state: %+v", active)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		saved, err := worlds.LockPersonalTx(ctx, tx, save.WorldID)
		if err != nil {
			return struct{}{}, err
		}
		_, changed, err := exploration.RecordMechanismTx(ctx, tx, saved, main.Key, states[0].Object)
		if changed {
			t.Fatal("replaying an existing activation created a new effect")
		}
		return struct{}{}, err
	}); err != nil {
		t.Fatal(err)
	}
}
