//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresPlanarOutsideAggroAllowsGrowthWithoutAffinity(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and production GNS")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	store, work, executable, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	layout := filepath.Join(work, "planar-aggro-map.json")
	if err := os.WriteFile(layout, []byte(`{"format_version":1,"maps":[
		{"key":"expedition","name":"Planar range","capacity":2,
		"bounds":{"min":{"x":-4500,"z":-4500},"max":{"x":4500,"z":4500}},
		"camp":{"x":0,"z":0},"guards":[{"x":1600,"z":0}],
		"guard_spawn_keys":["scout"],"detection_range":200,"ordinary_guard_respawn_seconds":120}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(map[string]any{"format_version": 1,
		"database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": layout,
			"effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	origin, _ := startProductionRecoveryHost(t, ctx, executable, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, origin: origin, store: store}
	pilot := fixture.createPilot(t)
	token := pilot.session.AccessToken
	db := store.DB()
	bag, err := assets.NewRepository(db, assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	book := assets.ItemStack{Key: "character-exp-large", Quantity: 1}
	if err := bag.CreditReward(ctx, pilot.character, "audit", "outdoor-growth", assets.WalletAmounts{assets.GoldCurrency: 100}, book); err != nil {
		t.Fatal(err)
	}
	var entry gameEntry
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &entry, http.StatusOK)
	link, conn, welcome := joinCampaignFixture(t, ctx, testSockets(t), entry.Grant, nil)
	waitForEnteredVisitSeat(t, ctx, db, pilot.character, entry.Grant.Room.ID)
	isMessage := func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }
	at := func(match func(*wire.Snapshot, *wire.Actor) bool) *wire.Snapshot {
		t.Helper()
		return waitForUDP(t, ctx, link, isMessage, func(packet *wire.Packet) bool {
			snap := packet.GetSnapshot()
			actor := controlledFixtureActor(snap)
			if actor == nil {
				return false
			}
			player := combat.ReadView(netcode.ActorState{Data: actor.Data})
			if actor.X != 0 || actor.Z != 0 || player.Health != player.MaxHealth {
				t.Fatalf("fixture moved into aggro or took damage: %v, %v", actor, player)
			}
			return match(snap, actor)
		}).GetSnapshot()
	}
	fire := func(seq uint64) {
		t.Helper()
		snap := at(func(snap *wire.Snapshot, actor *wire.Actor) bool {
			ready := slices.ContainsFunc(combat.ReadView(netcode.ActorState{Data: actor.Data}).GetProjectileSkills(),
				func(skill *combat.ProjectileSkillView) bool {
					return skill.Action == ExpeditionBow && skill.ReadyTick <= snap.Tick
				})
			return ready
		})
		packet := &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{Epoch: snap.Epoch, IssuedTick: snap.Tick,
			Sequence: seq, ControlledActorId: snap.ControlledActorId, Kind: ExpeditionBow,
			Payload: expeditionArrowPayload(controlledFixtureActor(snap).MotionRevision, projectile.Point{X: 1}),
		}}}
		sendUDP(t, link, conn, packet)
		result := waitForUDP(t, ctx, link, isMessage, func(p *wire.Packet) bool { return p.GetResult().GetSequence() == seq }).GetResult()
		if result.Code != wire.ResultCode_RESULT_CODE_APPLIED {
			t.Fatalf("arrow %d not applied: %v", seq, result)
		}
	}
	growth := map[string]any{"seat_character_id": pilot.character, "change": map[string]any{
		"character": pilot.character, "operation": "experience", "materials": []assets.ItemStack{book},
	}}
	growthPath := "/v1/rooms/" + entry.Grant.Room.ID + "/character-growth"
	at(func(snapshot *wire.Snapshot, _ *wire.Actor) bool { return snapshot.Tick >= welcome.Baseline.Tick+120 })
	fire(1)
	at(func(snapshot *wire.Snapshot, _ *wire.Actor) bool {
		for _, actor := range snapshot.Actors {
			if actor.Id == uint32(ArenaNPC) {
				view := combat.ReadView(netcode.ActorState{Data: actor.Data})
				return actor.X == 1600 && view.Health < view.MaxHealth
			}
		}
		return false
	})
	fixture.call(t, http.MethodPost, growthPath, token, growth, nil, http.StatusOK, "outside-aggro-growth")
	fire(2)
	fire(3)
	awaitRecovery(t, ctx, func() bool {
		var committed bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM exploration_guard_refreshes WHERE world_id=$1 AND spawn_key='scout')`,
			entry.Grant.Room.WorldID).Scan(&committed)
		if err != nil {
			t.Fatal(err)
		}
		return committed
	})
	affinity, err := roles.ReadAffinityExperience(ctx, db, pilot.character)
	if err != nil || affinity != 0 {
		t.Fatalf("a guard which never targeted the roster awarded %d affinity (%v)", affinity, err)
	}
}
