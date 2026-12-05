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

func TestActivityRestrictionStaysWithSeatAcrossFighterSwitch(t *testing.T) {
	layout := residencyLayout(0)
	layout.Blockers = nil
	world, err := expeditionLibrary(t).NewFormationExpedition(&layout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = world.Close() })
	w := world.(*formationExpedition)
	const seat netcode.ActorID = 1
	initial, err := json.Marshal(combat.PlayerProfile{
		Formation: &combat.FormationAdmission{ID: "team", Active: "alpha", Members: []combat.FormationMember{
			{ID: "alpha", Template: "vanguard"}, {ID: "bravo", Template: "vanguard"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	frame := dungeonTick(t, w, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: seat, Join: true, Initial: initial}}})
	alpha := dungeonFighter(t, frame, seat)
	players := []netcode.PlayerInput{{Actor: seat, Observing: true, Move: netcode.Direction{X: 1}}}
	switchTo := func(actor netcode.ActorID, slot byte) []netcode.Command {
		return []netcode.Command{{Actor: seat, ControlledActor: actor, Kind: combat.SwitchFighterAction, Payload: []byte{slot}}}
	}
	patch := func(id netcode.ActorID, policy combat.ActivityPolicy) netcode.RoomSignal {
		t.Helper()
		payload, err := json.Marshal(combat.ActivityUpdate{Seat: id, Policy: policy})
		if err != nil {
			t.Fatal(err)
		}
		return netcode.RoomSignal{Name: combat.ActivitySignal, Payload: payload}
	}
	frame = dungeonTick(t, w, netcode.TickInput{Commands: switchTo(alpha.ID, 1)})
	bravo := dungeonFighter(t, frame, seat)
	if !frame.CommandApplied[0] || bravo.ID == alpha.ID {
		t.Fatal("expected control to move to the second fighter")
	}
	policy := combat.ActivityPolicy{Revision: 2, Bounds: &combat.ActivityBounds{
		Min: combat.SpawnPosition{X: bravo.X - 400, Z: bravo.Z - 400},
		Max: combat.SpawnPosition{X: bravo.X + 20, Z: bravo.Z + 400},
	}}
	frame = dungeonTick(t, w, netcode.TickInput{Players: players, Signals: []netcode.RoomSignal{patch(seat, policy)}})
	if frame.SignalResults[0].Rejected || dungeonFighter(t, frame, seat).X != bravo.X {
		t.Fatal("the task restriction did not reach the currently controlled fighter")
	}
	frame = dungeonTick(t, w, netcode.TickInput{Players: players, Commands: switchTo(bravo.ID, 0),
		Signals: []netcode.RoomSignal{patch(alpha.ID, combat.ActivityPolicy{Revision: 3})}})
	if !frame.SignalResults[0].Rejected || !frame.CommandApplied[0] || dungeonFighter(t, frame, seat).X != alpha.X {
		t.Fatal("a withdrawn fighter's ID bypassed the seat restriction when switching back")
	}
	frame = dungeonTick(t, w, netcode.TickInput{Players: players,
		Signals: []netcode.RoomSignal{patch(seat, combat.ActivityPolicy{Revision: 3})}})
	if frame.SignalResults[0].Rejected || dungeonFighter(t, frame, seat).X <= policy.Bounds.Max.X {
		t.Fatal("completing the task did not remove the seat's restriction")
	}
}

func TestActivityRestrictionReachesFighterAdmittedInSameTick(t *testing.T) {
	layout := residencyLayout(0)
	layout.Blockers = nil
	world, err := expeditionLibrary(t).NewFormationExpedition(&layout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = world.Close() })
	w := world.(*formationExpedition)
	const seat netcode.ActorID = 1
	encode := func(value any) []byte {
		t.Helper()
		payload, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	single := func(id string) combat.FormationAdmission {
		return combat.FormationAdmission{ID: id, Active: id, Members: []combat.FormationMember{{ID: id, Template: "vanguard"}}}
	}
	group := single("alpha")
	first := dungeonTick(t, w, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: seat, Join: true,
		Initial: encode(combat.PlayerProfile{Formation: &group})}}})
	old := dungeonFighter(t, first, seat)
	policy := combat.ActivityPolicy{Revision: 2, Bounds: &combat.ActivityBounds{
		Min: combat.SpawnPosition{X: old.X - 200, Z: old.Z - 200},
		Max: combat.SpawnPosition{X: old.X + 10, Z: old.Z + 200},
	}}
	players := []netcode.PlayerInput{{Actor: seat, Observing: true, Move: netcode.Direction{X: 1}}}
	replacement := single("bravo")
	replacement.Revision = 1
	edit := combat.FormationEdit{Phase: combat.FormationPrepare, Seat: seat, Token: "test-roster", Formation: replacement}
	prepared := dungeonTick(t, w, netcode.TickInput{Signals: []netcode.RoomSignal{
		{Name: combat.EditFormationSignal, Payload: encode(edit)},
	}})
	if prepared.SignalResults[0].Rejected || dungeonFighter(t, prepared, seat).ID != old.ID {
		t.Fatal("preparing the roster edit must retain the active body")
	}
	edit.Phase = combat.FormationApply
	changed := dungeonTick(t, w, netcode.TickInput{Players: players, Signals: []netcode.RoomSignal{
		{Name: combat.EditFormationSignal, Payload: encode(edit)},
		{Name: combat.ActivitySignal, Payload: encode(combat.ActivityUpdate{Seat: seat, Policy: policy})},
	}})
	newBody := dungeonFighter(t, changed, seat)
	if newBody.ID == old.ID || changed.SignalResults[0].Rejected || changed.SignalResults[1].Rejected {
		t.Fatalf("formation edit and task restriction must both succeed: %+v", changed.SignalResults)
	}
	continued := dungeonFighter(t, dungeonTick(t, w, netcode.TickInput{Players: players}), seat)
	if newBody.X != old.X || continued.X != old.X {
		t.Fatalf("newly admitted fighter crossed the task boundary: %d then %d, limit %d", newBody.X, continued.X, policy.Bounds.Max.X)
	}
}

func TestExpeditionFormationHandsOffControlWithoutHandingOffCombat(t *testing.T) {
	lib := expeditionLibrary(t)
	layout := residencyLayout(0)
	layout.Guards[0] = exploration.Point{X: 1220, Z: 500}
	layout.DetectionRange = 1000
	layout.Blockers = nil
	const seat netcode.ActorID = 1
	for _, forbid := range []bool{false, true} {
		name := "switch_allowed"
		if forbid {
			name = "dungeon_locks_switch"
		}
		t.Run(name, func(t *testing.T) {
			layout := layout
			layout.ForbidCharacterSwitch = forbid
			world, err := lib.NewFormationExpedition(&layout)
			if err != nil {
				t.Fatal(err)
			}
			w := world.(*formationExpedition)
			defer w.Close()
			cfg := netcode.DefaultRoomConfig()
			cfg.MaxPlayers = 1
			if err := w.ConfigureRoom(cfg); err != nil {
				t.Fatal(err)
			}
			healthA, healthB, damage := int32(160), int32(87), int32(12)
			initial, err := json.Marshal(combat.PlayerProfile{
				Spawn: &combat.SpawnPosition{X: 900, Z: 500},
				Formation: &combat.FormationAdmission{ID: "party", Active: "alpha", Members: []combat.FormationMember{
					{ID: "alpha", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true, Health: &healthA,
						Attributes: combat.FighterAttributes{Damage: &damage}}},
					{ID: "bravo", Template: "farshot", Profile: combat.PlayerProfile{Campaign: true, Health: &healthB}},
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			history := make(expeditionHistory)
			observing := true
			step := func(input netcode.TickInput) netcode.Frame {
				t.Helper()
				input.Tick = w.tick + 1
				input.Players = []netcode.PlayerInput{{Actor: seat, Observing: observing}}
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
			first := step(netcode.TickInput{Seats: []netcode.SeatChange{{Actor: seat, Join: true, Initial: initial}}})
			idx := slices.IndexFunc(first.Actors, func(a netcode.ActorState) bool { return a.ControlledBy == seat })
			if idx < 0 {
				t.Fatal("no controllable formation body")
			}
			alpha := first.Actors[idx]
			payload := binary.LittleEndian.AppendUint32(nil, alpha.MotionRevision)
			payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC))
			fight := step(netcode.TickInput{Commands: []netcode.Command{{Actor: seat, ControlledActor: alpha.ID,
				Sequence: 1, Kind: ArenaMelee, Payload: payload, ViewTick: 1}}})
			if !fight.CommandApplied[0] {
				t.Fatal("could not start the first character's attack")
			}
			switchCommand := netcode.Command{Actor: seat, ControlledActor: alpha.ID, Sequence: 2, Kind: combat.SwitchFighterAction, Payload: []byte{1}}
			switched := step(netcode.TickInput{Commands: []netcode.Command{switchCommand}})
			if forbid {
				if switched.CommandApplied[0] || history[alpha.ID].ControlledBy != seat {
					t.Fatal("dungeon changed control despite its switch rule")
				}
				return
			}
			if !switched.CommandApplied[0] || history[alpha.ID].ControlledBy != 0 || !combat.ReadView(history[alpha.ID]).GetWithdrawing() {
				t.Fatal("first character should remain present after relinquishing control")
			}
			idx = slices.IndexFunc(switched.Actors, func(a netcode.ActorState) bool { return a.ControlledBy == seat })
			if idx < 0 {
				t.Fatal("no control after switching")
			}
			bravo := switched.Actors[idx]
			if bravo.ID == alpha.ID || combat.ReadView(bravo).GetCharacterId() != "bravo" || combat.ReadView(bravo).GetHealth() != healthB {
				t.Fatalf("control inherited the wrong body or health: %+v", combat.ReadView(bravo))
			}
			image, err := w.SaveReplayState()
			if err != nil {
				t.Fatal(err)
			}
			if err := w.RestoreReplayState(image); err != nil {
				t.Fatal(err)
			}
			handoff, err := w.CaptureSeatTransfer(seat)
			var passage combat.FormationPassage
			if err != nil || json.Unmarshal(handoff, &passage) != nil || passage.Formation == nil ||
				passage.Formation.Active != "bravo" || passage.Health != healthB || len(passage.Formation.Members) != 2 {
				t.Fatalf("room restored or exported the wrong formation: %s, %v", handoff, err)
			}
			hitByAlpha, hitOnAlpha := false, false
			const disconnectedTicks = 3
			for index := range int(cfg.TicksPerSecond) {
				observing = index >= disconnectedTicks
				for _, event := range step(netcode.TickInput{}).Events {
					if event.Kind == ArenaHitEvent && event.Value > 0 {
						hitByAlpha = hitByAlpha || event.Source == alpha.ID && event.Target == ArenaNPC
						hitOnAlpha = hitOnAlpha || event.Source == ArenaNPC && event.Target == alpha.ID
					}
				}
			}
			if !hitByAlpha || !hitOnAlpha {
				t.Fatalf("outgoing and incoming combat must resolve on the original body: dealt=%t received=%t", hitByAlpha, hitOnAlpha)
			}
			if _, present := history[alpha.ID]; present {
				t.Fatal("first character never finished withdrawing")
			}
			var progress combat.FormationProgress
			if err := json.Unmarshal(history[bravo.ID].SeatData, &progress); err != nil || progress.Health["alpha"] >= healthA {
				t.Fatalf("withdrawn character's own damage was not retained: %+v, %v", progress, err)
			}
		})
	}
}

func TestExpeditionFormationSelectsNextLivingBodyAfterDefeat(t *testing.T) {
	lib := expeditionLibrary(t)
	for _, lock := range []string{"open", "manual_switch_locked"} {
		t.Run(lock, func(t *testing.T) {
			layout := residencyLayout(0)
			layout.ForbidCharacterSwitch = lock == "manual_switch_locked"
			world, err := lib.NewFormationExpedition(&layout)
			if err != nil {
				t.Fatal(err)
			}
			w := world.(*formationExpedition)
			defer w.Close()
			cfg := netcode.DefaultRoomConfig()
			cfg.MaxPlayers = 1
			if err := w.ConfigureRoom(cfg); err != nil {
				t.Fatal(err)
			}
			const seat netcode.ActorID = 1
			zero := int32(0)
			initial, err := json.Marshal(combat.PlayerProfile{Formation: &combat.FormationAdmission{ID: "team", Active: "alpha",
				Members: []combat.FormationMember{
					{ID: "alpha", Template: "hero", Profile: combat.PlayerProfile{Campaign: true}},
					{ID: "bravo", Template: "hero", Profile: combat.PlayerProfile{Campaign: true, Health: &zero}},
					{ID: "charlie", Template: "hero", Profile: combat.PlayerProfile{Campaign: true}},
				}}})
			if err != nil {
				t.Fatal(err)
			}
			step := func(changes ...netcode.SeatChange) netcode.Frame {
				t.Helper()
				frame, err := w.Step(netcode.TickInput{Tick: w.tick + 1, Seats: changes,
					Players: []netcode.PlayerInput{{Actor: seat, Observing: true}}}, expeditionHistory{})
				if err != nil {
					t.Fatal(err)
				}
				return frame
			}
			controlled := func(frame netcode.Frame) netcode.ActorState {
				t.Helper()
				index := slices.IndexFunc(frame.Actors, func(actor netcode.ActorState) bool { return actor.ControlledBy == seat })
				if index < 0 {
					t.Fatal("no controlled character")
				}
				return frame.Actors[index]
			}
			defeat := func(actor netcode.ActorState) {
				t.Helper()
				index := slices.Index(w.players, actor.ID)
				if index < 0 || lib.restoreExpeditionPlayer(w.handle, index, 0, 0) != 0 {
					t.Fatal("could not set the fixture fighter's health to zero")
				}
			}
			alpha := controlled(step(netcode.SeatChange{Actor: seat, Join: true, Initial: initial}))
			defeat(alpha)
			fallen := controlled(step())
			if view := combat.ReadView(fallen); view.GetHealth() != 0 || !view.GetAwaitingFormationSwitch() {
				t.Fatalf("first defeat should wait for the automatic switch: %v", view)
			}
			switched := step()
			charlie := controlled(switched)
			if view := combat.ReadView(charlie); view.GetCharacterId() != "charlie" || view.GetHealth() <= 0 || view.GetAwaitingFormationSwitch() {
				t.Fatalf("control should skip defeated bravo and go to living charlie: %v", view)
			}
			index := slices.IndexFunc(switched.Actors, func(actor netcode.ActorState) bool { return actor.ID == alpha.ID })
			if index < 0 || !combat.ReadView(switched.Actors[index]).GetWithdrawing() || switched.Actors[index].ControlledBy != 0 {
				t.Fatal("switching after defeat removed or continued to control the original body")
			}
			defeat(charlie)
			last := controlled(step())
			var progress combat.FormationProgress
			if err := json.Unmarshal(last.SeatData, &progress); err != nil || !progress.AllDefeated() ||
				combat.ReadView(last).GetAwaitingFormationSwitch() || controlled(step()).ID != charlie.ID {
				t.Fatalf("a defeated formation should stay defeated while no character can take control: %+v (%v)", progress, err)
			}
		})
	}
}
