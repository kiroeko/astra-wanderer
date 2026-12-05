package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresFarmSerializesAssetsWithReconciliation(t *testing.T) {
	store := testStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	if err := RegisterFarmConfig(ctx, store.Configs); err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Harvest fixture", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "Harvest fixture", "farm-hero", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(farm.State{Plots: map[string]farm.Crop{
		"1": {Planter: character.ID, ReadyAt: time.Now().Add(-time.Hour)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	world := worlds.Snapshot{ID: rand.Text(), Revision: 1, Data: data}
	exec(`INSERT INTO world_states (id, owner_id, mode_key, format_version, state_data) VALUES ($1, $2, $3, 1, $4)`,
		world.ID, account.ID, farm.Mode, data)
	exec(`INSERT INTO item_stacks (character_id, item_key, quantity) VALUES ($1, 'farm-turnip', 2)`, character.ID)
	blocker, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := assets.LockCharacterTx(ctx, blocker, character.ID); err != nil {
		t.Fatal(err)
	}
	work, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer work.Rollback()
	var pid int
	if err := work.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		if _, err := assets.LockCharacterTx(ctx, work, character.ID); err != nil {
			result <- err
			return
		}
		service := &Service{Store: store, Configs: store.Configs}
		_, _, err := service.applyFarmAction(ctx, work, world, account.ID, "1", rand.Text(),
			farmOperation{Operation: "harvest", Character: character.ID})
		result <- err
	}()
	for {
		var waiting bool
		err := store.DB().QueryRowContext(ctx, `SELECT wait_event_type IS NOT DISTINCT FROM 'Lock' FROM pg_stat_activity WHERE pid = $1`, pid).
			Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("harvest did not wait for the asset lock: %v", err)
		case <-ctx.Done():
			t.Fatal("harvest failed to reach the asset lock")
		case <-time.After(5 * time.Millisecond):
		}
	}
	var quantity int64
	if err := blocker.QueryRowContext(ctx, `SELECT quantity FROM item_stacks
		WHERE character_id = $1 AND item_key = 'farm-turnip' FOR UPDATE NOWAIT`, character.ID).Scan(&quantity); err != nil || quantity != 2 {
		t.Fatalf("harvest touched inventory before locking character: quantity %d, %v", quantity, err)
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("harvest did not resume after reconciliation")
	}
	if err := work.Commit(); err != nil {
		t.Fatal(err)
	}
	drop := rand.Text()
	exec(`INSERT INTO exploration_drops (id, room_id, map_key, character_id, position_x, position_z, item_key, quantity,
		expires_at, claimed_at,level_after,experience_after) VALUES ($1, 'room', 'map', $2, 0, 0, 'ore', 2, now(), now(),1,0)`, drop, character.ID)
	exec(`INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
		VALUES ($1, 'loot', $2, 0, 'ore', 2)`, character.ID, drop)
	read := func() []string {
		t.Helper()
		issues, err := backend.InTx(ctx, store, func(tx *sql.Tx) ([]string, error) {
			return CheckAssetReconciliation(ctx, tx, character.ID)
		})
		if err != nil {
			t.Fatal(err)
		}
		return issues
	}
	if issues := read(); len(issues) != 0 {
		t.Fatalf("valid farm and loot receipts would block reconciliation: %v", issues)
	}
	exec(`INSERT INTO asset_ledger_wallet_deltas (ledger_id, currency_key, delta)
		SELECT id, 'shard', 1 FROM asset_ledger WHERE source = 'loot' AND character_id = $1 AND receipt_id = $2`,
		character.ID, drop)
	if issues := read(); !slices.Equal(issues, []string{"loot_evidence"}) {
		t.Fatalf("an item-only receipt authorized an unexpected currency line: %v", issues)
	}
	exec(`DELETE FROM asset_ledger_wallet_deltas d USING asset_ledger l
		WHERE d.ledger_id = l.id AND l.source = 'loot' AND l.character_id = $1 AND l.receipt_id = $2`,
		character.ID, drop)
	exec(`DELETE FROM asset_ledger WHERE source = 'farm' AND character_id = $1`, character.ID)
	exec(`UPDATE asset_ledger SET item_delta = 1 WHERE source = 'loot' AND character_id = $1 AND receipt_id = $2`, character.ID, drop)
	if issues := read(); !slices.Equal(issues, []string{"farm_evidence", "loot_evidence"}) {
		t.Fatalf("missing harvest or changed loot evidence escaped reconciliation: %v", issues)
	}
}
