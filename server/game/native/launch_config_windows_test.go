//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresLaunchConfigurationExposesItsWorldAndDungeon(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	var launch, settings map[string]json.RawMessage
	for path, output := range map[string]*map[string]json.RawMessage{
		filepath.Join("..", "..", "configs", "config.launch.json"): &launch,
		config: &settings,
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, output); err != nil {
			t.Fatal(err)
		}
	}
	var host map[string]json.RawMessage
	if err := json.Unmarshal(settings["host"], &host); err != nil {
		t.Fatal(err)
	}
	delete(host, "exploration_config")
	delete(host, "udp_ca")
	host["direct_ip"] = json.RawMessage("true")
	settings["host"], _ = json.Marshal(host)
	settings["gameplay"] = launch["gameplay"]
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}
	origin, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, store: store, origin: origin}
	pilot := fixture.createPilot(t)
	var activities []game.Activity
	fixture.call(t, http.MethodGet, "/v1/activities", pilot.session.AccessToken, nil, &activities, http.StatusOK)
	if len(activities) != 1 || activities[0].Key != "forest-trial" {
		t.Fatalf("launch listed unexpected activities: %+v", activities)
	}
	input := map[string]string{"play": "solo"}
	for _, mode := range []string{"arena", "farm", "skyway"} {
		fixture.call(t, http.MethodPost, "/v1/activities/"+mode+"/enter", pilot.session.AccessToken, input, nil, http.StatusNotFound)
	}
	fixture.call(t, http.MethodPost, "/v1/personal-worlds/forest-home/open", pilot.session.AccessToken,
		map[string]string{"character_id": pilot.character}, nil, http.StatusNotFound)
	var entry struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", pilot.session.AccessToken, struct{}{}, &entry, http.StatusOK)
	if entry.Grant.Room.Mode != "expedition" {
		t.Fatalf("launch selected unexpected world: %+v", entry.Grant.Room)
	}
	sockets := testSockets(t)
	joinCampaignFixture(t, ctx, sockets, entry.Grant, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), pilot.character, entry.Grant.Room.ID)
	fixture.call(t, http.MethodPost, "/v1/activities/forest-trial/enter", pilot.session.AccessToken, input, &entry, http.StatusOK)
	if entry.Grant.Room.Mode != "forest-trial" {
		t.Fatalf("launch did not admit the configured dungeon: %+v", entry.Grant.Room)
	}
	joinCampaignFixture(t, ctx, sockets, entry.Grant, nil)

	explorer := fixture.createPilot(t)
	if _, err := store.DB().ExecContext(ctx, `UPDATE personal_world_positions SET x=6000,z=-1600 WHERE character_id=$1`, explorer.character); err != nil {
		t.Fatal(err)
	}
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", explorer.session.AccessToken, struct{}{}, &entry, http.StatusOK)
	joinCampaignFixture(t, ctx, sockets, entry.Grant, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), explorer.character, entry.Grant.Room.ID)
	var chamber admission.Grant
	fixture.call(t, http.MethodPost, "/v1/rooms/"+entry.Grant.Room.ID+"/portals/chamber", explorer.session.AccessToken,
		map[string]string{"character_id": explorer.character}, &chamber, http.StatusOK, "launch-chamber")
	if chamber.Room.Mode != "forest-chamber" || chamber.Room.WorldID != entry.Grant.Room.WorldID {
		t.Fatalf("launch did not link the configured secondary map to the main world: %+v", chamber.Room)
	}
	joinCampaignFixture(t, ctx, sockets, chamber, nil)
}
