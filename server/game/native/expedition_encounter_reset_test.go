//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"reflect"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionResetMatchesOnlyTheRejectedCriticalDefeat(t *testing.T) {
	layout := residencyLayout(0)
	layout.Drop = &exploration.Drop{Item: "ore", Quantity: 1}
	layout.CriticalEncounters = []exploration.CriticalEncounter{{Key: "warden", Guard: 1}}
	layout.GuardSpawnKeys = []string{"warden"}
	layout.OrdinaryGuardRespawnSeconds = 1
	lib := expeditionLibrary(t)
	const player netcode.ActorID = 7
	join := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player, Join: true,
		Initial: []byte(`{"attributes":{"attack_damage":1000000}}`)}},
		Players: []netcode.PlayerInput{{Actor: player, Observing: true}}}
	playing := netcode.TickInput{Players: join.Players}
	leave := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player}}}
	reset := func(tick netcode.Tick, guards ...netcode.ActorID) netcode.RoomSignal {
		return netcode.RoomSignal{Name: exploration.EncounterResetSignal, Payload: exploration.EncounterResetPayload(tick, guards)}
	}
	for _, mode := range []string{"active", "dormant"} {
		t.Run(mode, func(t *testing.T) {
			original, resumed := residencyWorld(t, lib, layout), residencyWorld(t, lib, layout)
			first := residencyStep(t, original, join)
			tick, oldHistory := defeatExpeditionGuard(t, original, first, player)
			if len(original.guardRespawns) != 0 {
				t.Fatal("a critical guard was queued for an ordinary respawn")
			}
			duringReset := playing
			if mode == "dormant" {
				residencyStep(t, original, leave)
				if original.last.npcCount != 0 {
					t.Fatal("defeated guard did not go dormant")
				}
				duringReset = netcode.TickInput{}
			}
			image, err := original.SaveReplayState()
			if err != nil {
				t.Fatal(err)
			}
			if err := resumed.RestoreReplayState(image); err != nil {
				t.Fatal(err)
			}
			duringReset.Signals = []netcode.RoomSignal{reset(tick, ArenaNPC, player), reset(tick, ArenaNPC), reset(tick, ArenaNPC)}
			before := residencyStep(t, original, duringReset)
			after := residencyStep(t, resumed, duringReset)
			if !reflect.DeepEqual(before, after) || len(after.SignalResults) != 3 || !after.SignalResults[0].Rejected ||
				after.SignalResults[1].Rejected || after.SignalResults[2].Rejected {
				t.Fatal("invalid, repeated and restored signals did not resolve deterministically")
			}
			if mode == "dormant" {
				if len(after.Actors) != 0 {
					t.Fatal("a reset materialized the cold guard")
				}
				after = residencyStep(t, resumed, join)
			}
			guard := residencyActor(t, after, ArenaNPC)
			view := combat.ReadView(guard)
			if guard.MotionRevision != 1 || guard.X != layout.Guards[0].X || guard.Z != layout.Guards[0].Z ||
				view.GetHealth() <= 0 || view.GetHealth() != view.GetMaxHealth() {
				t.Fatalf("reset did not restore the authored guard, or duplicate signal changed it: %+v, %v", guard, view)
			}
			payload := binary.LittleEndian.AppendUint32(nil, oldHistory[player].MotionRevision)
			payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC))
			if resumed.aim(oldHistory, netcode.Command{Actor: player, Payload: payload, ViewTick: 1}, 0, &expeditionCommand{}) {
				t.Fatal("a lag-compensated attack could still target the previous guard incarnation")
			}
			residencyStep(t, resumed, leave)
			next, _ := defeatExpeditionGuard(t, resumed, residencyStep(t, resumed, join), player)
			playing.Signals = []netcode.RoomSignal{reset(tick, ArenaNPC)}
			after = residencyStep(t, resumed, playing)
			playing.Signals = nil
			if after.SignalResults[0].Rejected || combat.ReadView(residencyActor(t, after, ArenaNPC)).GetHealth() != 0 ||
				resumed.guardInstances[ArenaNPC].Defeat != next {
				t.Fatal("a delayed retry incorrectly revived a later defeat")
			}
		})
	}
}

func TestExpeditionOrdinaryGuardKeepsRespawnDeadlineAcrossTakeover(t *testing.T) {
	layout := residencyLayout(0)
	layout.GuardSpawnKeys = []string{"patrol"}
	layout.OrdinaryGuardRespawnSeconds = 1
	lib := expeditionLibrary(t)
	const player netcode.ActorID = 7
	join := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player, Join: true,
		Initial: []byte(`{"attributes":{"attack_damage":1000000}}`)}},
		Players: []netcode.PlayerInput{{Actor: player, Observing: true}}}
	for _, mode := range []string{"active", "dormant"} {
		t.Run(mode, func(t *testing.T) {
			original, resumed := residencyWorld(t, lib, layout), residencyWorld(t, lib, layout)
			config := netcode.DefaultRoomConfig()
			config.TicksPerSecond = 30
			for _, world := range []*expedition{original, resumed} {
				if err := world.ConfigureRoom(config); err != nil {
					t.Fatal(err)
				}
			}
			defeat, _ := defeatExpeditionGuard(t, original, residencyStep(t, original, join), player)
			playing := netcode.TickInput{Players: join.Players}
			if mode == "dormant" {
				residencyStep(t, original, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player}}})
				playing = netcode.TickInput{}
			}
			image, err := original.SaveReplayState()
			if err != nil {
				t.Fatal(err)
			}
			if err := resumed.RestoreReplayState(image); err != nil {
				t.Fatal(err)
			}
			due := defeat + netcode.Tick(config.TicksPerSecond)
			var frame netcode.Frame
			for original.tick < due {
				live := residencyStep(t, original, playing)
				frame = residencyStep(t, resumed, playing)
				if !reflect.DeepEqual(live, frame) {
					t.Fatalf("authorities disagree at tick %d", original.tick)
				}
				if mode == "active" && original.tick < due && combat.ReadView(residencyActor(t, frame, ArenaNPC)).GetHealth() != 0 {
					t.Fatal("guard respawned before its simulation deadline")
				}
				if mode == "dormant" && len(frame.Actors) != 0 {
					t.Fatal("respawn timer materialized a guard in a cold cell")
				}
			}
			if mode == "dormant" {
				frame = residencyStep(t, resumed, join)
			}
			guard := residencyActor(t, frame, ArenaNPC)
			view := combat.ReadView(guard)
			if guard.MotionRevision != 1 || view.GetHealth() <= 0 || view.GetHealth() != view.GetMaxHealth() {
				t.Fatalf("guard did not respawn at its original deadline: %+v, %v", guard, view)
			}
		})
	}
}

func TestExpeditionInheritedCooldownSurvivesCheckpoint(t *testing.T) {
	layout := residencyLayout(0)
	layout.GuardSpawnKeys = []string{"patrol"}
	layout.OrdinaryGuardRespawnSeconds = 1
	lib := expeditionLibrary(t)
	original, resumed := residencyWorld(t, lib, layout), residencyWorld(t, lib, layout)
	const player netcode.ActorID = 7
	join := netcode.TickInput{InitialWorldData: exploration.EncodeRoomStart(exploration.WorldRank{Revision: 1, Level: 1}, []exploration.GuardCooldown{{Spawn: 1, Ticks: 5}}),
		Seats: []netcode.SeatChange{{Actor: player, Join: true}}, Players: []netcode.PlayerInput{{Actor: player, Observing: true}}}
	before := residencyStep(t, original, join)
	if len(before.Actors) != 1 {
		t.Fatal("the inherited cooldown exposed a guard before its deadline")
	}
	image, err := original.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.RestoreReplayState(image); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 6; i++ {
		input := netcode.TickInput{Players: join.Players}
		want := residencyStep(t, original, input)
		got := residencyStep(t, resumed, input)
		if !reflect.DeepEqual(want, got) || (len(got.Actors) == 2) != (i == 6) {
			t.Fatalf("inherited cooldown did not survive checkpoint at tick %d: %+v", i, got)
		}
	}
}

func TestExpeditionSpawnGateAndPermanentDefeatSurviveCheckpoint(t *testing.T) {
	layout := residencyLayout(0)
	layout.Guards = append(layout.Guards, exploration.Point{X: 400, Z: 900})
	layout.GuardSpawnKeys = []string{"spent", "gated"}
	never := uint32(0)
	layout.GuardSpawns = map[string]exploration.GuardSpawnRule{
		"spent": {RespawnSeconds: &never}, "gated": {InitialDelaySeconds: 2},
	}
	lib := expeditionLibrary(t)
	original, resumed := residencyWorld(t, lib, layout), residencyWorld(t, lib, layout)
	const player netcode.ActorID = 7
	players := []netcode.PlayerInput{{Actor: player, Observing: true}}
	initial := exploration.EncodeRoomStart(exploration.WorldRank{Revision: 1, Level: 1}, []exploration.GuardCooldown{
		{Spawn: 1, Ticks: exploration.GuardPermanentlyDefeated},
	})
	if frame := residencyStep(t, original, netcode.TickInput{InitialWorldData: initial,
		Seats: []netcode.SeatChange{{Actor: player, Join: true}}, Players: players}); len(frame.Actors) != 1 {
		t.Fatalf("an unready guard appeared: %+v", frame.Actors)
	}
	wait := uint32(60)
	gate := exploration.GuardCooldown{Spawn: 2, Activation: &wait}
	signal := netcode.RoomSignal{Name: exploration.GuardSpawnActivationSignal, Payload: gate.EncodeActivation()}
	residencyStep(t, original, netcode.TickInput{Players: players, Signals: []netcode.RoomSignal{signal}})
	image, err := original.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.RestoreReplayState(image); err != nil {
		t.Fatal(err)
	}
	for i := 3; i <= 6; i++ {
		update := netcode.TickInput{Players: players, Signals: []netcode.RoomSignal{signal}}
		want := residencyStep(t, original, update)
		got := residencyStep(t, resumed, update)
		if !reflect.DeepEqual(want, got) || (len(got.Actors) == 2) != (i == 6) {
			t.Fatalf("guard enabling changed with replay or repeated signal at tick %d: %+v", i, got)
		}
	}
}

func defeatExpeditionGuard(t *testing.T, world *expedition, before netcode.Frame, player netcode.ActorID) (netcode.Tick, expeditionHistory) {
	t.Helper()
	history := make(expeditionHistory)
	for _, actor := range before.Actors {
		history[actor.ID] = actor
	}
	payload := binary.LittleEndian.AppendUint32(nil, history[player].MotionRevision)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC))
	attack := netcode.Command{Actor: player, Kind: ArenaMelee, Payload: payload, ViewTick: world.tick}
	playing := netcode.TickInput{Players: []netcode.PlayerInput{{Actor: player, Observing: true}}}
	frame, err := world.Step(netcode.TickInput{Tick: world.tick + 1, Players: playing.Players, Commands: []netcode.Command{attack}}, history)
	if err != nil || !slices.Equal(frame.CommandApplied, []bool{true}) {
		t.Fatalf("could not start the lethal hit: %v, %v", frame.CommandApplied, err)
	}
	for range 12 {
		frame = residencyStep(t, world, playing)
		if slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
			return event.Kind == ArenaDefeatedEvent && event.Target == ArenaNPC
		}) {
			return world.tick, history
		}
	}
	t.Fatal("the authoritative simulation never defeated the guard")
	return 0, nil
}
