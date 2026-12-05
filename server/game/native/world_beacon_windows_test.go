//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresBeaconRecoversWholeFormation(t *testing.T) {
	dsn := os.Getenv("ASTRA_TEST_POSTGRES_DSN")
	if dsn == "" || os.Getenv("ASTRA_NATIVE_DLL") == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	origin, _ := startNativeWorldFixture(t, ctx, []string{"expedition", "forest-chamber"}, nil)
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	username, password := strings.ToLower(rand.Text()), rand.Text()
	const fighterSave = `{"level":1,"attributes":{"max_health":200}}`
	pilot := registerFixtureCampaignPlayer(t, ctx, store, origin, username, password, "Beacon fixture", []byte(fighterSave))
	parked, err := store.CreateCharacter(ctx, pilot.AccountID, "Reserve", "farshot", []byte(fighterSave))
	if err != nil {
		t.Fatal(err)
	}
	var session backend.Session
	var save game.PlayerSave
	call := func(path, token string, input, output any, expected int) {
		t.Helper()
		if code, err := nativeRecoveryHTTP(ctx, origin+path, token, input, output); err != nil || code != expected {
			t.Fatalf("%s: got HTTP %d, want %d (%v)", path, code, expected, err)
		}
	}
	call("/v1/sessions", "", map[string]string{"username": username, "password": password}, &session, http.StatusCreated)
	call("/v1/player-save", session.AccessToken, nil, &save, http.StatusOK)
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET world_level=2,unlocked_world_level=2,world_level_revision=2
			WHERE account_id=$1`, pilot.AccountID); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE player_formations SET second_character_id=$2 WHERE account_id=$1 AND active`,
			pilot.AccountID, parked.ID); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health) VALUES ($1,50),($2,0)`,
			pilot.ID, parked.ID); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, worlds.WritePersonalPosition(ctx, tx, save.WorldID, pilot.ID, save.WorldMode, worlds.PersonalPosition{})
	}); err != nil {
		t.Fatal(err)
	}
	var entry struct{ Grant admission.Grant }
	call("/v1/player-save/continue", session.AccessToken, struct{}{}, &entry, http.StatusOK)
	grant := entry.Grant
	link, connection, err := testSockets(t).Dial(grant.Room.Node.UDP, true)
	if err != nil {
		t.Fatal(err)
	}
	defer link.Close()
	ticket, err := base64.RawURLEncoding.DecodeString(grant.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	welcome := waitForUDP(t, ctx, link, func(event netcode.TransportEvent) bool {
		if event.Kind == netcode.Connected {
			sendUDP(t, link, connection, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
				Version: netcode.ProtocolVersion, Room: grant.Room.ID, Ticket: ticket,
			}}})
		}
		return event.Kind == netcode.Message
	}, func(p *wire.Packet) bool { return p.GetWelcome() != nil || p.GetFailure() != nil }).GetWelcome()
	if welcome == nil {
		t.Fatal("the authority did not welcome the beacon fixture")
	}
	acknowledgeProductionWelcome(t, link, connection, welcome)
	controlled := func(snapshot *wire.Snapshot) *combat.View {
		for _, actor := range snapshot.GetActors() {
			if actor.GetId() == snapshot.GetControlledActorId() {
				return combat.ReadView(netcode.ActorState{Data: actor.GetData()})
			}
		}
		return nil
	}
	if first := controlled(welcome.Baseline); first.GetCharacterId() != pilot.ID {
		t.Fatalf("expected the protagonist on join, got %v", first)
	}
	message := func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message }
	full := welcome.Baseline
	if view := controlled(full); view.GetHealth() != view.GetMaxHealth() {
		full = waitForUDP(t, ctx, link, message, func(packet *wire.Packet) bool {
			view := controlled(packet.GetSnapshot())
			return view.GetCharacterId() == pilot.ID && view.GetHealth() == view.GetMaxHealth()
		}).GetSnapshot()
	}
	sendUDP(t, link, connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: full.Epoch, Sequence: 1, IssuedTick: full.Tick + 1, Kind: combat.SwitchFighterAction,
		ControlledActorId: full.ControlledActorId, Payload: []byte{1},
	}}})
	changed := waitForUDP(t, ctx, link, message, func(packet *wire.Packet) bool {
		return controlled(packet.GetSnapshot()).GetCharacterId() == parked.ID
	}).GetSnapshot()
	if view := controlled(changed); view.GetHealth() == 0 || view.GetHealth() != view.GetMaxHealth() {
		t.Fatalf("the switched reserve was expected to be fully healed: %+v", view)
	}
	awaitRecovery(t, ctx, func() bool {
		var first, second int32
		err := store.DB().QueryRowContext(ctx, `SELECT a.health,b.health FROM player_character_vitals a
			JOIN player_character_vitals b ON b.character_id=$2 WHERE a.character_id=$1`, pilot.ID, parked.ID).Scan(&first, &second)
		return err == nil && first == controlled(full).GetMaxHealth() && second == controlled(changed).GetMaxHealth()
	})
	call("/v1/player-save", session.AccessToken, nil, &save, http.StatusOK)
	if save.RevivalMap != "expedition" || save.RevivalPoint != "camp" {
		t.Fatalf("the server did not record the active owner's first automatic beacon visit: %+v", save)
	}
}
