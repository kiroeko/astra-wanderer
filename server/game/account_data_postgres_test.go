package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresGameAccountData(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	create := func(name string) backend.Character {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: name, Password: rand.Text()}, backend.Player)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, name, "export-hero", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	write := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	departing, neighbor, other := create("Departing player"), create("Neighbor player"), create("Other player")
	origin := time.Now().UTC().Truncate(time.Second)
	departingCrop, neighborCrop := farm.Crop{Planter: departing.ID, ReadyAt: origin}, farm.Crop{Planter: neighbor.ID, ReadyAt: origin.Add(time.Minute)}
	const highRevision = "9007199254740993"
	world := func(owner string, plots map[string]farm.Crop) string {
		t.Helper()
		raw, err := json.Marshal(farm.State{Plots: plots})
		if err != nil {
			t.Fatal(err)
		}
		id := rand.Text()
		write(`INSERT INTO world_states (id, owner_id, mode_key, format_version, revision, state_data) VALUES
			($1, $2, $3, 1, 9007199254740993, $4)`, id, owner, farm.Mode, raw)
		return id
	}
	ownedWorld := world(departing.AccountID, map[string]farm.Crop{"1": departingCrop, "2": neighborCrop})
	neighborWorld := world(neighbor.AccountID, map[string]farm.Crop{"2": neighborCrop, "3": departingCrop, "4": departingCrop})
	replantedWorld := world(other.AccountID, map[string]farm.Crop{"5": neighborCrop})

	ownDrop, peerDrop := rand.Text(), rand.Text()
	write(`INSERT INTO exploration_drops (id, room_id, map_key, character_id, position_x, position_z, item_key, quantity, experience, expires_at)
		VALUES ($1, 'export-room', 'export-map', $3, 10, 20, 'personal-drop', 1, 2, now()),
		($2, 'export-room', 'export-map', $4, 30, 40, 'neighbor-drop', 2, 3, now())`, ownDrop, peerDrop, departing.ID, neighbor.ID)
	plant := func(world, character, plot string) (id, request string) {
		t.Helper()
		id, request = rand.Text(), rand.Text()
		write(`INSERT INTO farm_actions (id, world_id, character_id, request_id, operation, plot, revision)
			VALUES ($1, $2, $3, $4, 'plant', $5, 1)`, id, world, character, request, plot)
		return id, request
	}
	ownAction, request := plant(ownedWorld, departing.ID, "1")
	peerAction, _ := plant(ownedWorld, neighbor.ID, "2")
	plant(neighborWorld, neighbor.ID, "2")
	plant(neighborWorld, departing.ID, "3")
	plant(neighborWorld, departing.ID, "4")
	plant(replantedWorld, departing.ID, "5")
	plant(replantedWorld, neighbor.ID, "5")

	out, err := store.ExportAccount(ctx, departing.AccountID, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	var gameData accountGameExport
	if err := json.Unmarshal(out.GameData, &gameData); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gameData.ExplorationDrops), ownDrop) || !strings.Contains(string(gameData.FarmActions), ownAction) {
		t.Fatal("own game records were missing")
	}
	for _, value := range []string{peerDrop, peerAction, neighbor.ID, request, `"request_id"`} {
		if strings.Contains(string(out.GameData), value) {
			t.Fatalf("game export revealed an unowned or internal value %q", value)
		}
	}
	farmData := gameData.FarmWorld
	if farmData == nil || farmData.ID != ownedWorld || farmData.Revision != highRevision || len(farmData.Plots) != 2 ||
		farmData.Plots["1"].Planter != departing.ID || farmData.Plots["2"].Planter != "" ||
		!farmData.Plots["2"].ReadyAt.Equal(neighborCrop.ReadyAt) {
		t.Fatalf("wrong owned farm projection: %+v", farmData)
	}

	_, err = backend.InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.ExecContext(ctx, `SELECT id FROM characters WHERE account_id = $1 FOR UPDATE`, departing.AccountID); err != nil {
			return struct{}{}, err
		}
		for range 2 {
			if err := PurgeAccountData(ctx, tx, departing.AccountID); err != nil {
				return struct{}{}, err
			}
		}
		// The platform performs these removals after running the game hook.
		if _, err := tx.ExecContext(ctx, `DELETE FROM world_states WHERE owner_id = $1`, departing.AccountID); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM characters WHERE account_id = $1`, departing.AccountID)
		return struct{}{}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(id, plot, revision string) {
		t.Helper()
		var version string
		var data []byte
		if err := store.DB().QueryRowContext(ctx, `SELECT revision::text, state_data FROM world_states WHERE id = $1`, id).Scan(&version, &data); err != nil {
			t.Fatal(err)
		}
		state, err := farm.Load(data)
		if err != nil || version != revision || len(state.Plots) != 1 || state.Plots[plot].Planter != neighbor.ID ||
			!state.Plots[plot].ReadyAt.Equal(neighborCrop.ReadyAt) {
			t.Fatalf("neighbor state changed incorrectly: revision %s, state %s, error %v", version, data, err)
		}
	}
	check(neighborWorld, "2", "9007199254740994")
	check(replantedWorld, "5", highRevision)
	var ownDrops, ownActions, peerDrops, peerActions int
	if err := store.DB().QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM exploration_drops WHERE character_id = $1),
		(SELECT count(*) FROM farm_actions WHERE character_id = $1),
		(SELECT count(*) FROM exploration_drops WHERE character_id = $2),
		(SELECT count(*) FROM farm_actions WHERE character_id = $2)`, departing.ID, neighbor.ID).
		Scan(&ownDrops, &ownActions, &peerDrops, &peerActions); err != nil || ownDrops != 0 || ownActions != 0 || peerDrops != 1 || peerActions != 2 {
		t.Fatalf("wrong game data remaining: departing drops/actions %d/%d, peer %d/%d, error %v",
			ownDrops, ownActions, peerDrops, peerActions, err)
	}
}
