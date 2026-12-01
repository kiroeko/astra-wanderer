package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresImportAccountFarm(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	create := func(name string) backend.Character {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: name, Password: rand.Text()}, backend.Player)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, name, "farm-hero", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	encode := func(plots map[string]farm.Crop) []byte {
		t.Helper()
		data, err := json.Marshal(farm.State{Plots: plots})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	seed := func(owner string, plots map[string]farm.Crop) string {
		t.Helper()
		id := rand.Text()
		exec(`INSERT INTO world_states (id, owner_id, mode_key, format_version, revision, state_data)
			VALUES ($1, $2, $3, 1, 9007199254740993, $4)`, id, owner, farm.Mode, encode(plots))
		return id
	}
	source, visitor, target, fresh := create("Source farm"), create("Farm visitor"), create("Destination farm"), create("New farm")
	at := time.Now().UTC().Truncate(time.Second)
	sourceCrop := farm.Crop{Planter: source.ID, ReadyAt: at.Add(time.Minute)}
	visitorCrop := farm.Crop{Planter: visitor.ID, ReadyAt: at.Add(2 * time.Minute)}
	ownedFarm := seed(source.AccountID, map[string]farm.Crop{"1": sourceCrop, "2": visitorCrop})
	targetFarm := seed(target.AccountID, map[string]farm.Crop{
		"3": {Planter: target.ID, ReadyAt: at},
		"4": visitorCrop,
	})
	exec(`INSERT INTO exploration_drops (id, room_id, map_key, character_id, position_x, position_z, item_key, quantity, experience, expires_at)
		VALUES ($1, 'archive-room', 'archive-map', $2, 0, 0, 'drop', 1, 2, now())`, rand.Text(), source.ID)
	exec(`INSERT INTO farm_actions (id, world_id, character_id, request_id, operation, plot, revision)
		VALUES ($1, $2, $3, $4, 'plant', '1', 1)`, rand.Text(), ownedFarm, source.ID, rand.Text())

	archive, err := store.ExportAccount(ctx, source.AccountID, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := PrepareAccountImportData(archive.GameData, []string{source.ID})
	if err != nil || plan.Apply == nil || !slices.Equal(plan.Sections, []string{"game_data.farm_world"}) ||
		!slices.Equal(plan.Skipped, []string{"game_data.exploration_drops", "game_data.farm_actions", "game_data.farm_world.visitor_plots"}) {
		t.Fatalf("unexpected farm archive plan: sections %v skipped %v error %v", plan.Sections, plan.Skipped, err)
	}
	apply := func(destination backend.Character, mapping string, plan backend.AccountImportGamePlan) error {
		_, err := backend.InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, plan.Apply(ctx, tx, destination.AccountID, map[string]string{source.ID: mapping})
		})
		return err
	}
	if err := apply(target, target.ID, plan); err != nil {
		t.Fatal(err)
	}
	if err := apply(target, target.ID, plan); err != nil {
		t.Fatal(err)
	}
	if err := apply(fresh, fresh.ID, plan); err != nil {
		t.Fatal(err)
	}
	check := func(account, revision string, plots map[string]farm.Crop) string {
		t.Helper()
		var id, storedRevision string
		var data []byte
		if err := store.DB().QueryRowContext(ctx, `SELECT id, revision::text, state_data FROM world_states
			WHERE owner_id = $1 AND mode_key = $2`, account, farm.Mode).Scan(&id, &storedRevision, &data); err != nil {
			t.Fatal(err)
		}
		if storedRevision != revision || !bytesEqualFarmState(data, plots) {
			t.Fatalf("wrong farm restore at revision %s: %s", storedRevision, data)
		}
		return id
	}
	if id := check(target.AccountID, "9007199254740994", map[string]farm.Crop{
		"1": {Planter: target.ID, ReadyAt: sourceCrop.ReadyAt}, "4": visitorCrop,
	}); id != targetFarm {
		t.Fatal("restoring an existing farm changed its identity")
	}
	if id := check(fresh.AccountID, "1", map[string]farm.Crop{
		"1": {Planter: fresh.ID, ReadyAt: sourceCrop.ReadyAt},
	}); id == ownedFarm || id == targetFarm {
		t.Fatal("new farm reused an existing world identity")
	}
	if err := apply(target, visitor.ID, plan); !errors.Is(err, backend.ErrInvalid) {
		t.Fatalf("invalid character mapping: %v", err)
	}

	occupied := map[string]farm.Crop{"1": visitorCrop, "4": visitorCrop}
	exec(`UPDATE world_states SET state_data = $2, revision = revision + 1 WHERE id = $1`, targetFarm, encode(occupied))
	if err := apply(target, target.ID, plan); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("overwriting a visitor's plot should fail, got %v", err)
	}
	check(target.AccountID, "9007199254740995", occupied)

	empty, err := PrepareAccountImportData(json.RawMessage(`{"farm_world":{"id":"source-farm","revision":"2","plots":{}}}`), []string{source.ID})
	if err != nil || empty.Apply == nil {
		t.Fatalf("explicit empty farm snapshot could not replace own plots: %v", err)
	}
	if err := apply(fresh, fresh.ID, empty); err != nil {
		t.Fatal(err)
	}
	check(fresh.AccountID, "2", map[string]farm.Crop{})
	var restoredHistory int
	if err := store.DB().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM exploration_drops WHERE character_id IN ($1, $2))
		+ (SELECT count(*) FROM farm_actions WHERE character_id IN ($1, $2))`, target.ID, fresh.ID).Scan(&restoredHistory); err != nil ||
		restoredHistory != 0 {
		t.Fatalf("historical game rows became active import data: %d (%v)", restoredHistory, err)
	}
}

func bytesEqualFarmState(data []byte, expected map[string]farm.Crop) bool {
	state, err := farm.Load(data)
	if err != nil || len(state.Plots) != len(expected) {
		return false
	}
	for spot, crop := range expected {
		got := state.Plots[spot]
		if got.Planter != crop.Planter || !got.ReadyAt.Equal(crop.ReadyAt) {
			return false
		}
	}
	return true
}

func TestImportAccountFarmRejectsInvalidPlots(t *testing.T) {
	for _, data := range []json.RawMessage{
		json.RawMessage(`{"farm_world":{"id":"farm","revision":"1","plots":{"7":{"ready_at":"2026-01-01T12:00:00Z"}}}}`),
		json.RawMessage(`{"farm_world":{"id":"farm","revision":"1","plots":{"1":{"planter":"peer","ready_at":"2026-01-01T12:00:00Z"}}}}`),
		json.RawMessage(`{"farm_world":{"id":"farm","revision":"1","plots":{"1":{"planter":"own"}}}}`),
		json.RawMessage(`{"farm_world":{"id":"farm","revision":"0","plots":{}}}`),
		json.RawMessage(`{"farm_actions":{"not":"array"}}`),
	} {
		if _, err := PrepareAccountImportData(data, []string{"own"}); !errors.Is(err, backend.ErrInvalid) {
			t.Fatalf("invalid farm archive accepted: %v", err)
		}
	}
}
