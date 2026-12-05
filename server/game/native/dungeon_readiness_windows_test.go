//go:build windows && amd64

package native

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func createDungeonPilotWithLowHealth(t *testing.T, fixture dungeonRewardFixture) dungeonRewardPilot {
	t.Helper()
	pilot := fixture.createPilot(t)
	characters, err := fixture.store.Characters(fixture.ctx, pilot.session.ID)
	if err != nil || len(characters) != 1 {
		t.Fatalf("read dungeon pilot: %+v (%v)", characters, err)
	}
	if err := fixture.store.SaveCharacter(fixture.ctx, pilot.session.ID, pilot.character, characters[0].Revision,
		[]byte(`{"level":1,"attributes":{"max_health":1,"attack_damage":250,"attack_range":1600}}`)); err != nil {
		t.Fatal(err)
	}
	return pilot
}

func TestPostgresDungeonWaitsForAllocatedTeammate(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	early, late := createDungeonPilotWithLowHealth(t, fixture), fixture.createPilot(t)
	for _, pilot := range []dungeonRewardPilot{early, late} {
		fixture.call(t, http.MethodPost, "/v1/activities/trial-combat/enter", pilot.session.AccessToken,
			map[string]string{"play": "multiplayer"}, nil, http.StatusOK)
	}
	fixture.readyMatch(t, early, late)
	ticket := func(pilot dungeonRewardPilot) admission.Grant {
		t.Helper()
		var match matchmaking.Status
		awaitRecovery(t, ctx, func() bool {
			fixture.call(t, http.MethodGet, "/v1/matchmaking/current", pilot.session.AccessToken, nil, &match, http.StatusOK)
			return match.Grant != nil
		})
		return *match.Grant
	}
	first, second := ticket(early), ticket(late)
	if first.Room.ID != second.Room.ID || first.Room.Capacity != 2 {
		t.Fatalf("expected two assigned places in one challenge: %+v, %+v", first.Room, second.Room)
	}
	client := testSockets(t)
	transport, _, welcome := joinCampaignFixture(t, ctx, client, first, nil)
	until := welcome.Baseline.Tick + uint64(4*welcome.GetTicksPerSecond())
	waitForUDP(t, ctx, transport, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		frame := packet.GetSnapshot()
		if frame == nil {
			return false
		}
		actor := controlledFixtureActor(frame)
		if actor == nil || combat.ReadView(netcode.ActorState{Data: actor.Data}).GetHealth() != 1 || actor.MoveUnitsPerTick != 0 {
			t.Fatal("the early player was exposed to combat while their teammate was loading")
		}
		for _, actor := range frame.Actors {
			if actor.Id >= uint32(ArenaNPC) {
				t.Fatal("the dungeon spawned an enemy before the matched group was ready")
			}
		}
		return frame.Tick >= until
	})
	guest, connection, secondPacket := connectCampaignFixture(t, ctx, client, second, nil)
	loading := secondPacket.GetWelcome()
	if loading == nil {
		t.Fatalf("the second seat could not attach: %v", secondPacket)
	}
	stillLoading := func(link *gns.Endpoint, connection netcode.Connection, welcome *wire.Welcome) {
		t.Helper()
		reportObservedSnapshot(t, link, connection, welcome.Baseline)
		waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			frame := packet.GetSnapshot()
			if frame == nil {
				return false
			}
			reportObservedSnapshot(t, link, connection, frame)
			if controlledFixtureActor(frame).GetMoveUnitsPerTick() != 0 {
				t.Fatal("network acknowledgement opened the dungeon without scene readiness")
			}
			for _, actor := range frame.Actors {
				if actor.Id >= uint32(ArenaNPC) {
					t.Fatal("an enemy spawned before the scene was ready")
				}
			}
			return frame.Tick >= welcome.Baseline.Tick+uint64(welcome.TicksPerSecond)
		})
	}
	acknowledgeProductionWelcome(t, guest, connection, loading)
	stillLoading(guest, connection, loading)
	guest.Close()
	guest, connection, secondPacket = connectCampaignFixture(t, ctx, client, second, loading.ResumeToken)
	rejoined := secondPacket.GetWelcome()
	if rejoined.GetActorId() != loading.ActorId || rejoined.GetBaseline().GetTick() <= loading.Baseline.Tick {
		t.Fatalf("the loading seat did not reattach to its original actor: %v", secondPacket)
	}
	acknowledgeProductionWelcome(t, guest, connection, rejoined)
	reportSceneReady(t, guest, connection, loading)
	stillLoading(guest, connection, rejoined)
	reportSceneReady(t, guest, connection, rejoined)
	defeatDungeonWarden(t, ctx, guest, connection)
}

func TestPostgresGodotReturnsAfterDungeonFailure(t *testing.T) {
	dsn, dll, godot := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_TEST_GODOT_EXE")
	if dsn == "" || dll == "" || godot == "" {
		t.Skip("requires PostgreSQL, GNS and the Godot .NET executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	if output, err := exec.CommandContext(ctx, "python", "-B", "../../scripts/prepare_godot_fixture.py", godot, fixture.work).CombinedOutput(); err != nil {
		t.Fatalf("prepare the Godot dungeon failure fixture: %v\n%s", err, output)
	}
	script, err := filepath.Abs("testdata/godot-dungeon-failure.gd")
	if err != nil {
		t.Fatal(err)
	}
	for _, automatic := range []string{"no", "yes"} {
		t.Run("automatic_"+automatic, func(t *testing.T) {
			pilot := createDungeonPilotWithLowHealth(t, fixture)
			fixture.call(t, http.MethodDelete, "/v1/sessions/current", pilot.session.AccessToken, nil, nil, http.StatusNoContent)
			run := exec.CommandContext(ctx, godot, "--headless", "--path", filepath.Join(fixture.work, "scene"), "--max-fps", "90", "--script", script)
			run.Env = append(os.Environ(), "ASTRA_DUNGEON_ORIGIN="+fixture.origin, "ASTRA_DUNGEON_USERNAME="+pilot.username,
				"ASTRA_DUNGEON_PASSWORD="+pilot.password, "ASTRA_DUNGEON_AUTOMATIC="+automatic)
			output, err := run.CombinedOutput()
			if err != nil || !strings.Contains(string(output), "DUNGEON_FAILURE_GODOT_PASS") {
				t.Fatalf("Godot did not present a terminal failure and return to the player's world: %v\n%s", err, output)
			}
		})
	}
}
