//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestSpatialHoldTiersUseReleasePoseAndSharedCooldown(t *testing.T) {
	layout := spatialCampaignLayout(t)
	layout.Spatial.Attacks[0].Hold = &combat.ChargeRules{MovePercent: 50, Tiers: []combat.ChargeTier{
		{HoldMS: 100, CooldownMS: 200, PowerPercent: 150},
		{HoldMS: 200, CooldownMS: 400, PowerPercent: 200},
	}}
	world := openSpatialCampaign(t, layout)
	member := combat.FormationMember{ID: "charge-fighter", Template: "starter"}
	input := netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{spatialCampaignJoin(t, member.ID, member)},
		Players: []netcode.PlayerInput{{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -400}}}}
	frame := stepSpatialCampaign(t, world, input)
	actor := dungeonFighter(t, frame, 1)
	baseSpeed := actor.MoveUnitsPerTick
	input.Seats = nil
	strike := func(tick netcode.Tick, action ...byte) netcode.Frame {
		t.Helper()
		input.Tick, input.Commands = tick, nil
		if action != nil {
			input.Commands = []netcode.Command{{Actor: 1, ControlledActor: actor.ID, Sequence: uint64(tick), Kind: 1, Payload: action}}
		}
		return stepSpatialCampaign(t, world, input)
	}
	verify := func(frame netcode.Frame, applied bool, maxTier uint32, wantWait uint64) {
		t.Helper()
		view := combat.ReadView(dungeonFighter(t, frame, 1))
		if len(frame.CommandApplied) != 1 || frame.CommandApplied[0] != applied || view.AttackReadyTick != wantWait ||
			(maxTier == 0 && len(view.Charges) != 0 || maxTier != 0 && (len(view.Charges) != 1 || view.Charges[0].Tier != maxTier)) {
			t.Fatalf("tick %d changed the action decision, hold, or cooldown: %v %v", input.Tick, frame.CommandApplied, view)
		}
	}
	strike(2, 1, combat.ChargePress)
	tap := strike(3, 1, combat.ChargeRelease)
	tapped := combat.ReadView(dungeonFighter(t, tap, 1)).AttackReadyTick
	verify(tap, true, 0, 29)
	if world.health(0) != 30 || world.health(1) != 45 {
		t.Fatal("an early release did not perform the tap's attack")
	}
	verify(strike(netcode.Tick(tapped-1), 3, combat.ChargePress), false, 0, tapped)
	strike(netcode.Tick(tapped), 3, combat.ChargePress)
	strike(netcode.Tick(tapped+5), 1, combat.ChargeAim)
	tierOne := strike(netcode.Tick(tapped + 6))
	projected := dungeonFighter(t, tierOne, 1)
	if projected.MoveUnitsPerTick != baseSpeed/2 || combat.ReadView(projected).Charges[0].Tier != 1 {
		t.Fatal("the first threshold did not slow the held fighter")
	}
	verify(strike(netcode.Tick(tapped+7), 3, combat.ChargeAim), true, 1, tapped)
	full := strike(netcode.Tick(tapped + 20))
	if len(full.Events) != 0 || combat.ReadView(dungeonFighter(t, full, 1)).Charges[0].Tier != 2 {
		t.Fatal("a full hold did not stay held or began its cooldown early")
	}
	saved, err := world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	world = openSpatialCampaign(t, layout)
	if err := world.RestoreReplayState(saved); err != nil {
		t.Fatal(err)
	}
	input.Players[0].Position.Y = 4000
	released := strike(netcode.Tick(tapped+21), 3, combat.ChargeRelease)
	verify(released, true, 0, tapped+45)
	if released.Events[0].Value != 30 || world.health(0) != 30 || world.health(1) != 15 {
		t.Fatalf("the full tier did not strike on the release floor and locked heading: %v", released.Events)
	}
	verify(strike(netcode.Tick(tapped+44), 1), false, 0, tapped+45)
	verify(strike(netcode.Tick(tapped+45), 1), true, 0, tapped+71)
}

func TestSpatialChargeInterruptionAndResistance(t *testing.T) {
	for _, check := range []struct {
		name    string
		enable  bool
		lethal  bool
		survive bool
	}{
		{name: "first-release"},
		{name: "later-living", enable: true, survive: true},
		{name: "later-lethal", enable: true, lethal: true},
		{name: "later-expired", enable: true},
	} {
		t.Run(check.name, func(t *testing.T) {
			layout := spatialCampaignLayout(t)
			layout.Spatial.ChargeResistance = check.enable
			layout.Spatial.Attacks[0].Hold = &combat.ChargeRules{Tiers: []combat.ChargeTier{
				{HoldMS: 50, CooldownMS: 500, PowerPercent: 150},
			}}
			strike := spatial.GuardStrike{Damage: 8, Range: 900, CooldownMS: 1500}
			if check.lethal {
				strike.Damage = 1000
			}
			layout.Spatial.Simulation.Regions[0].Guards[0].Strike = &strike
			world := openSpatialCampaign(t, layout)
			first := combat.FormationMember{ID: "charging", Template: "starter"}
			second := combat.FormationMember{ID: "other", Template: "starter"}
			player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -400}}
			frame := stepSpatialCampaign(t, world, netcode.TickInput{Tick: 1,
				Seats: []netcode.SeatChange{spatialCampaignJoin(t, first.ID, first, second)}, Players: []netcode.PlayerInput{player}})
			body := dungeonFighter(t, frame, 1)
			ms := uint32(500)
			if check.name == "later-expired" {
				ms = 1
			}
			data, _ := json.Marshal(combat.ChargeResistanceUpdate{Seat: 1, Body: body.ID, RemainingMS: ms})
			press := netcode.Command{Actor: 1, ControlledActor: body.ID, Kind: 1, Sequence: 1, Payload: []byte{1, combat.ChargePress}}
			frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player}, Commands: []netcode.Command{press},
				Signals: []netcode.RoomSignal{{Name: combat.ChargeResistanceSignal, Payload: data}}})
			if frame.SignalResults[0].Rejected == check.enable || !frame.CommandApplied[0] {
				t.Fatal("invalid resistance gate or rejected charge")
			}
			stepSpatialCampaign(t, world, netcode.TickInput{Tick: 5, Players: []netcode.PlayerInput{player}})
			player.Position.X = 800
			frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 6, Players: []netcode.PlayerInput{player}})
			canceled := slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
				return event.Kind == combat.ChargeCanceledEvent && event.Origin != nil && event.Origin.Sequence == 1
			})
			guardHit := slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
				return event.Kind == ArenaHitEvent && event.Source == spatialGuardBase && event.Target == body.ID && event.Value > 0
			})
			if !guardHit || canceled == check.survive || (len(world.state.Seats[1].fighter().Holds) != 0) != check.survive {
				t.Fatalf("the actual guard hit resolved interruption incorrectly: %v", frame.Events)
			}
			if check.survive {
				change := netcode.Command{Actor: 1, ControlledActor: body.ID, Kind: combat.SwitchFighterAction, Payload: []byte{1}}
				frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 7, Players: []netcode.PlayerInput{player}, Commands: []netcode.Command{change}})
				if !frame.CommandApplied[0] || len(world.state.Seats[1].Formation.Bodies[0].Holds) != 0 ||
					!slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool { return event.Kind == combat.ChargeCanceledEvent }) {
					t.Fatal("the controlled character's unfinished hold survived a switch")
				}
			}
		})
	}
}
