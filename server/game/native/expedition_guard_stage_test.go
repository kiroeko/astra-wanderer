//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"encoding/json"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionQuestStagesWakeOnlySelectedNearbyGuards(t *testing.T) {
	lib := expeditionLibrary(t)
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.Guards = []exploration.Point{{X: 1220, Z: 500}, {X: 1500, Z: 600}, {X: 50_000, Z: 40_000}}
	layout.DetectionRange = 900
	w := residencyWorld(t, lib, layout)
	const player netcode.ActorID = 1
	policy := func(revision uint64, enabled byte) combat.ActivityPolicy {
		stage := &combat.GuardStage{}
		if enabled != 0 {
			stage.Enabled = []byte{enabled}
		}
		return combat.ActivityPolicy{Revision: revision, GuardStage: stage}
	}
	first := policy(1, 1)
	initial, err := json.Marshal(combat.PlayerProfile{Activity: &first})
	if err != nil {
		t.Fatal(err)
	}
	history := make(expeditionHistory)
	step := func(input netcode.TickInput) netcode.Frame {
		t.Helper()
		input.Tick = w.tick + 1
		input.Players = []netcode.PlayerInput{{Actor: player, Observing: true}}
		frame, err := w.Step(input, history)
		if err != nil {
			t.Fatal(err)
		}
		clear(history)
		for _, actor := range frame.Actors {
			history[actor.ID] = actor
		}
		return frame
	}
	assertGuards := func(frame netcode.Frame, want ...netcode.ActorID) {
		t.Helper()
		var guards []netcode.ActorID
		for _, actor := range frame.Actors {
			if actor.ID >= ArenaNPC {
				guards = append(guards, actor.ID)
			}
		}
		if !slices.Equal(guards, want) || w.residency.status.ActiveGuards != len(want) {
			t.Fatalf("active guards = %v, want %v. Simulated = %d", guards, want, w.residency.status.ActiveGuards)
		}
	}
	frame := step(netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player, Join: true, Initial: initial}}})
	assertGuards(frame, ArenaNPC)
	actor := residencyActor(t, frame, player)
	payload := binary.LittleEndian.AppendUint32(nil, actor.MotionRevision)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC))
	frame = step(netcode.TickInput{Commands: []netcode.Command{{Actor: player, Sequence: 1, Kind: ArenaMelee, ViewTick: w.tick, Payload: payload}}})
	if !frame.CommandApplied[0] || combat.ReadView(residencyActor(t, frame, player)).GetAttackImpactTick() == 0 {
		t.Fatal("test did not queue an impact on the first stage guard")
	}
	change := func(next combat.ActivityPolicy) netcode.TickInput {
		t.Helper()
		payload, err := json.Marshal(combat.ActivityUpdate{Actor: player, Policy: next})
		if err != nil {
			t.Fatal(err)
		}
		return netcode.TickInput{Signals: []netcode.RoomSignal{{Name: combat.ActivitySignal, Payload: payload}}}
	}
	frame = step(change(policy(2, 6)))
	assertGuards(frame, ArenaNPC+1)
	if frame.SignalResults[0].Rejected || combat.ReadView(residencyActor(t, frame, player)).GetAttackImpactTick() != 0 {
		t.Fatal("the stage transition left a pending hit on the retired guard")
	}
	assertGuards(step(change(first)), ArenaNPC+1)
	image, err := w.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	w = residencyWorld(t, lib, layout)
	if err := w.RestoreReplayState(image); err != nil {
		t.Fatal(err)
	}
	assertGuards(step(netcode.TickInput{}), ArenaNPC+1)
	assertGuards(step(change(policy(3, 0))))
	assertGuards(step(change(policy(4, 1))), ArenaNPC)
}
