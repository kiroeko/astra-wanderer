//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestSpatialWeaponSweepUsesTimedContactAndSurvivesReplay(t *testing.T) {
	for _, test := range []struct {
		name     string
		occluded bool
	}{
		{name: "target between poses"},
		{name: "target behind a wall", occluded: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			layout := spatialCampaignLayout(t)
			boxes := []spatial.Box{{Min: spatial.Point{X: -100, Y: 400, Z: 1_650}, Max: spatial.Point{X: 100, Y: 1_350, Z: 2_150}}}
			sweep := spatial.Attack{Kind: 1, Name: "weapon-sweep", Damage: 12, CooldownMS: 70, Boxes: boxes,
				Sweep: []spatial.SweepPose{
					{AtMS: 80, Offset: spatial.Point{X: -1_600}},
					{AtMS: 95, Offset: spatial.Point{X: 1_600}},
					{AtMS: 165, Offset: spatial.Point{X: -1_600}},
					{AtMS: 180, Offset: spatial.Point{X: 1_600}},
				}}
			layout.Spatial.Attacks = []spatial.Attack{sweep, {Kind: 6, Name: "fixed-range", Damage: 9, CooldownMS: 500, Boxes: boxes}}
			if test.occluded {
				layout.Spatial.MeleeBlockers = []spatial.Box{{Min: spatial.Point{X: 400, Z: -2_000}, Max: spatial.Point{X: 450, Y: 1_750, Z: 2_000}}}
			}
			world := openSpatialCampaign(t, layout)
			player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -400}}
			seats := []netcode.SeatChange{spatialCampaignJoin(t, "left", combat.FormationMember{ID: "left", Template: "starter"},
				combat.FormationMember{ID: "right", Template: "starter"})}
			frame := stepSpatialCampaign(t, world, netcode.TickInput{Tick: 1, Players: []netcode.PlayerInput{player}, Seats: seats})
			source := dungeonFighter(t, frame, player.Actor).ID
			full := world.health(0)
			strike := netcode.Command{Actor: player.Actor, ControlledActor: source, Kind: 1, Payload: []byte{1}, Sequence: 7}
			frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player}, Commands: []netcode.Command{strike}})
			if !frame.CommandApplied[0] || world.health(0) != full || len(world.state.Strikes) != 1 {
				t.Fatalf("the sweep did not wait for its active window: %+v", frame)
			}
			var hits int
			var restored bool
			finish := netcode.Tick(2) + world.residencyTicks(180)
			for tick := netcode.Tick(3); tick <= finish; tick++ {
				input := netcode.TickInput{Tick: tick, Players: []netcode.PlayerInput{player}}
				if tick == 3 {
					input.Commands = []netcode.Command{{Actor: player.Actor, ControlledActor: source, Kind: combat.SwitchFighterAction, Payload: []byte{1}}}
				}
				frame = stepSpatialCampaign(t, world, input)
				for _, event := range frame.Events {
					if event.Kind != ArenaHitEvent || event.Origin == nil || event.Origin.Sequence != strike.Sequence {
						continue
					}
					hits++
					if event.Source != source || event.Origin.Ordinal != 0 || event.Target != spatialGuardBase || event.Value != 12 {
						t.Fatalf("unexpected swept hit: %+v", event)
					}
				}
				if hits > 0 && !restored {
					data, err := world.SaveReplayState()
					if err != nil {
						t.Fatal(err)
					}
					world = openSpatialCampaign(t, layout)
					if err := world.RestoreReplayState(data); err != nil {
						t.Fatal(err)
					}
					restored = true
				}
			}
			wantHits, wantHealth := 1, full-12
			if test.occluded {
				wantHits, wantHealth = 0, full
			}
			if hits != wantHits || world.health(0) != wantHealth || len(world.state.Strikes) != 0 {
				t.Fatalf("sweep resolved to %d hits and %d HP, want %d hits and %d HP", hits, world.health(0), wantHits, wantHealth)
			}
			fixed := netcode.Command{Actor: player.Actor, ControlledActor: dungeonFighter(t, frame, player.Actor).ID, Kind: 6, Payload: []byte{1}, Sequence: 8}
			frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: finish + 1, Players: []netcode.PlayerInput{player}, Commands: []netcode.Command{fixed}})
			if !frame.CommandApplied[0] || len(world.state.Strikes) != 0 || world.health(0) != wantHealth-9*int32(wantHits) ||
				slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
					return event.Kind == ArenaHitEvent && event.Source == source
				}) {
				t.Fatalf("fixed range did not resolve with the currently controlled fighter: %+v", frame)
			}
		})
	}
}
