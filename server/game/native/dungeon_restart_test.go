//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestDungeonWaitsForRevivalBeforeFailureAndRestartsOnlyOnce(t *testing.T) {
	world := revivalDungeon(t, 1)
	initial := dungeonRevivalSeat(t, 1, 2, combat.RevivalSkills{
		OnDefeat: combat.RevivalEffect{HealthPercent: 50, DelayMS: 180},
	})
	players := []netcode.PlayerInput{{Actor: 1, Observing: true}}
	frame := beginDungeon(t, world, players, initial)
	original := dungeonFighter(t, frame, 1)
	guard := dungeonGuard(t, frame)
	if world.lib.damageExpeditionNPC(world.handle, 0, 1, 30) <= 0 {
		t.Fatal("could not wound the guard before the retry")
	}
	for world.dungeon.Phase == combat.DungeonFighting && world.tick < 250 {
		frame = dungeonTick(t, world, netcode.TickInput{Players: players})
	}
	fighter := dungeonFighter(t, frame, 1)
	if world.dungeon.Phase != combat.DungeonReviving || combat.ReadView(fighter).GetHealth() != 0 {
		t.Fatalf("death did not preserve the triggered passive: %+v (%v)", world.dungeon, combat.ReadView(fighter))
	}
	pending := world.forms[1].Fighters["pilot"].Revival
	if pending == nil {
		t.Fatal("missing scheduled revival")
	}
	due := pending.Due
	image, err := world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := world.RestoreReplayState(image); err != nil {
		t.Fatal(err)
	}
	for world.tick < due {
		frame = dungeonTick(t, world, netcode.TickInput{Players: players})
		if world.tick < due && world.dungeon.Phase != combat.DungeonReviving {
			t.Fatalf("attempt ended before due tick %d", due)
		}
	}
	revived := dungeonFighter(t, frame, 1)
	if world.dungeon.Phase != combat.DungeonFighting || combat.ReadView(revived).GetHealth() != 1 ||
		revived.ID != fighter.ID || revived.X != fighter.X || revived.Z != fighter.Z {
		t.Fatalf("revival did not restore control in place at tick %d: %+v", due, combat.ReadView(revived))
	}
	for world.dungeon.Phase == combat.DungeonFighting && world.tick < 500 {
		dungeonTick(t, world, netcode.TickInput{Players: players})
	}
	if world.dungeon.Phase != combat.DungeonFailed {
		t.Fatal("the second defeat should end the first attempt")
	}
	paid := combat.DungeonRetryDecision{Attempt: 1, ID: strings.Repeat("a", 64)}
	payload, err := json.Marshal(paid)
	if err != nil {
		t.Fatal(err)
	}
	signal := netcode.RoomSignal{Name: combat.DungeonRetrySignal, Payload: payload}
	frame = dungeonTick(t, world, netcode.TickInput{Players: players, Signals: []netcode.RoomSignal{signal, signal}})
	second := dungeonFighter(t, frame, 1)
	if world.dungeon.Attempt != 2 || world.dungeon.Phase != combat.DungeonPreparing || second.ID == original.ID ||
		second.X != original.X || second.Z != original.Z || combat.ReadView(second).GetHealth() != 2 ||
		frame.SignalResults[0].Rejected || frame.SignalResults[1].Rejected || len(frame.Events) != 0 || world.last.npcCount != 0 {
		t.Fatalf("retry did not prepare the simulation once without starting combat: %+v %+v", world.dungeon, frame.Events)
	}
	preparedAt := world.tick
	image, err = world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := world.RestoreReplayState(image); err != nil {
		t.Fatal(err)
	}
	frame = dungeonTick(t, world, netcode.TickInput{Players: players, Signals: []netcode.RoomSignal{signal}})
	if frame.SignalResults[0].Rejected || len(frame.Events) != 0 || world.dungeon.Phase != combat.DungeonPreparing ||
		dungeonFighter(t, frame, 1).ID != second.ID {
		t.Fatal("the old approval reset a room that was already restarted")
	}
	players[0].ObservedSnapshot = preparedAt
	frame = dungeonTick(t, world, netcode.TickInput{Players: players})
	freshGuard := dungeonGuard(t, frame)
	restarts := 0
	for _, event := range frame.Events {
		if event.Kind == combat.DungeonRetriedEvent {
			restarts++
			if string(event.ServerData) != string(payload) {
				t.Fatalf("the start settled a different retry: %s", event.ServerData)
			}
		}
	}
	if world.dungeon.Phase != combat.DungeonFighting || restarts != 1 || freshGuard.MotionRevision == guard.MotionRevision ||
		combat.ReadView(freshGuard).GetHealth() != combat.ReadView(guard).GetMaxHealth() ||
		combat.ReadView(freshGuard).GetAttackImpactTick() <= uint64(world.tick) {
		t.Fatalf("the observed retry did not start a fresh encounter: %+v %+v", world.dungeon, frame.Events)
	}
	frame = dungeonTick(t, world, netcode.TickInput{Players: players, Signals: []netcode.RoomSignal{signal}})
	if frame.SignalResults[0].Rejected || slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
		return event.Kind == combat.DungeonRetriedEvent
	}) {
		t.Fatal("replaying the approval settled the same attempt again")
	}
}

func TestDungeonAllyRevivalSurvivesCasterDefeat(t *testing.T) {
	world := revivalDungeon(t, 2)
	players := []netcode.PlayerInput{{Actor: 1, Observing: true}, {Actor: 2, Observing: true}}
	healer := dungeonRevivalSeat(t, 2, 200, combat.RevivalSkills{Ally: combat.AllyRevival{
		RevivalEffect: combat.RevivalEffect{DelayMS: 250, HealthPercent: 30},
		Range:         2_000, CooldownMS: 1_000,
	}})
	downed := dungeonRevivalSeat(t, 1, 200, combat.RevivalSkills{})
	frame := beginDungeon(t, world, players, downed, healer)
	target, caster := dungeonFighter(t, frame, 1), dungeonFighter(t, frame, 2)
	setDefeated := func(actor netcode.ActorState) {
		t.Helper()
		seat := slices.Index(world.players, actor.ID)
		if seat < 0 || world.lib.restoreExpeditionPlayer(world.handle, seat, 0, 0) != 0 {
			t.Fatal("could not defeat player for the fixture")
		}
	}
	setDefeated(target)
	dungeonTick(t, world, netcode.TickInput{Players: players})
	var payload [8]byte
	binary.LittleEndian.PutUint32(payload[:4], caster.MotionRevision)
	binary.LittleEndian.PutUint32(payload[4:], uint32(target.ID))
	frame = dungeonTick(t, world, netcode.TickInput{Players: players, Commands: []netcode.Command{{
		Actor: 2, ControlledActor: caster.ID, Kind: combat.AllyRevivalAction, Sequence: 1, Payload: payload[:],
	}}})
	if !frame.CommandApplied[0] {
		t.Fatal("living healer could not apply the authored revival skill")
	}
	due := world.forms[1].Fighters["pilot"].Revival.Due
	setDefeated(caster)
	frame = dungeonTick(t, world, netcode.TickInput{Players: players})
	if world.dungeon.Phase != combat.DungeonReviving || combat.ReadView(dungeonFighter(t, frame, 2)).GetHealth() != 0 {
		t.Fatal("a pending ally skill did not keep the challenge alive after the caster fell")
	}
	for world.tick < due {
		frame = dungeonTick(t, world, netcode.TickInput{Players: players})
	}
	if revived := dungeonFighter(t, frame, 1); revived.ID != target.ID || combat.ReadView(revived).GetHealth() != 60 ||
		world.dungeon.Phase != combat.DungeonFighting {
		t.Fatalf("the ally did not recover in place at the due tick: %+v", combat.ReadView(revived))
	}
}

func revivalDungeon(t *testing.T, seats int) *formationExpedition {
	t.Helper()
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.Guards[0] = exploration.Point{X: layout.Camp.X + 450, Z: layout.Camp.Z}
	layout.DetectionRange = 2_000
	layout.DungeonTargets = []uint32{1}
	layout.DungeonRetries = 1
	w, err := expeditionLibrary(t).NewFormationExpedition(&layout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers = seats
	if err := w.(*formationExpedition).ConfigureRoom(config); err != nil {
		t.Fatal(err)
	}
	return w.(*formationExpedition)
}

func beginDungeon(t *testing.T, world *formationExpedition, players []netcode.PlayerInput, seats ...netcode.SeatChange) netcode.Frame {
	t.Helper()
	dungeonTick(t, world, netcode.TickInput{Players: players, Seats: seats})
	for i := range players {
		players[i].ObservedSnapshot = world.tick
	}
	return dungeonTick(t, world, netcode.TickInput{Players: players})
}

func dungeonRevivalSeat(t *testing.T, seat netcode.ActorID, health int32, skills combat.RevivalSkills) netcode.SeatChange {
	t.Helper()
	profile := combat.PlayerProfile{Campaign: true, Revival: skills, Attributes: combat.FighterAttributes{MaxHealth: &health}}
	initial, err := json.Marshal(combat.PlayerProfile{Formation: &combat.FormationAdmission{ID: "roster", Active: "pilot",
		Members: []combat.FormationMember{{ID: "pilot", Template: "vanguard", Profile: profile}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return netcode.SeatChange{Actor: seat, Join: true, Initial: initial}
}

func dungeonTick(t *testing.T, world *formationExpedition, input netcode.TickInput) netcode.Frame {
	t.Helper()
	input.Tick = world.tick + 1
	frame, err := world.Step(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func dungeonFighter(t *testing.T, frame netcode.Frame, seat netcode.ActorID) netcode.ActorState {
	t.Helper()
	for _, actor := range frame.Actors {
		if actor.ControlledBy == seat {
			return actor
		}
	}
	t.Fatalf("no fighter for seat %d", seat)
	return netcode.ActorState{}
}

func dungeonGuard(t *testing.T, frame netcode.Frame) netcode.ActorState {
	t.Helper()
	for _, actor := range frame.Actors {
		if actor.ID == ArenaNPC {
			return actor
		}
	}
	t.Fatal("no active dungeon guard")
	return netcode.ActorState{}
}
