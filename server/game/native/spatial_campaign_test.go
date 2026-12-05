//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func spatialCampaignLayout(t *testing.T) exploration.Layout {
	t.Helper()
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	layout := layouts[slices.IndexFunc(layouts, func(m exploration.Layout) bool { return m.Key == "skyway" })]
	layout.SpatialCampaign = true
	return layout
}

func openSpatialCampaign(t *testing.T, layout exploration.Layout) *spatialExpedition {
	t.Helper()
	world, err := expeditionLibrary(t).NewSpatialExpedition(&layout, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = world.Close() })
	return world.(*spatialExpedition)
}

func stepSpatialCampaign(t *testing.T, world *spatialExpedition, input netcode.TickInput) netcode.Frame {
	t.Helper()
	frame, err := world.Step(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func spatialCampaignJoin(t *testing.T, lead string, members ...combat.FormationMember) netcode.SeatChange {
	t.Helper()
	data, err := json.Marshal(combat.PlayerProfile{Formation: &combat.FormationAdmission{ID: "base", Active: lead, Members: members}})
	if err != nil {
		t.Fatal(err)
	}
	return netcode.SeatChange{Actor: 1, Join: true, Initial: data}
}

func TestSpatialCampaignUsesFighterStatsAndIndependentActionCooldowns(t *testing.T) {
	layout := spatialCampaignLayout(t)
	scale := exploration.DefaultEncounterScaling()
	layout.EncounterScaling = &scale
	style := *layout.Spatial
	quick := style.Attacks[0]
	quick.Kind, quick.Name, quick.Damage, quick.CooldownMS = 6, "quick-hit", 5, 100
	style.Attacks = append(style.Attacks, quick)
	layout.Spatial = &style
	world := openSpatialCampaign(t, layout)
	power, reach := int32(8), int32(850)
	member := combat.FormationMember{ID: "fighter", Template: "starter",
		Profile: combat.PlayerProfile{Attributes: combat.FighterAttributes{Damage: &power, Range: &reach}}}
	player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -400}}
	start := exploration.WorldRank{Level: 2, Revision: 1}
	frame := stepSpatialCampaign(t, world, netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{spatialCampaignJoin(t, "fighter", member)},
		Players: []netcode.PlayerInput{player}, InitialWorldData: exploration.EncodeRoomStart(start, nil)})
	body := dungeonFighter(t, frame, 1)
	strike := netcode.Command{Actor: 1, ControlledActor: body.ID, Kind: 1, Payload: []byte{1}}
	frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player}, Commands: []netcode.Command{strike}})
	if !frame.CommandApplied[0] || frame.Events[0].Value != 12 || world.health(0) != 44 || world.health(1) != 45 {
		t.Fatalf("scaled strike did not hit only the ground guard: %+v", frame)
	}
	fast := strike
	fast.Kind = quick.Kind
	strike.BufferUntil = 100
	frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 3, Players: []netcode.PlayerInput{player}, Commands: []netcode.Command{strike, fast}})
	if frame.CommandApplied[0] || !frame.CommandApplied[1] || len(frame.CommandDeferredUntil) != 2 ||
		frame.CommandDeferredUntil[0] != 28 || frame.Events[0].Value != 4 {
		t.Fatalf("independent cooldown or buffered receipt incorrect: %+v", frame)
	}
	player.Position.X = 500
	rank := exploration.WorldRank{Level: 4, Revision: 2}
	frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 4, Players: []netcode.PlayerInput{player},
		Signals: []netcode.RoomSignal{{Name: exploration.WorldRankSignal, Payload: rank.Encode()}}})
	if health := combat.ReadView(dungeonFighter(t, frame, 1)).Health; health != 191 || world.state.GuardEncounters[0].Level != 2 {
		t.Fatalf("nearby guard did not counter with the locked encounter damage: health=%d", health)
	}
	passage, err := world.CaptureSeatTransfer(1)
	if err != nil {
		t.Fatal(err)
	}
	var carried combat.FormationPassage
	if err := json.Unmarshal(passage, &carried); err != nil {
		t.Fatal(err)
	}
	destination := openSpatialCampaign(t, layout)
	config := destination.config
	config.TicksPerSecond = 30
	if err := destination.ConfigureRoom(config); err != nil {
		t.Fatal(err)
	}
	profile, err := json.Marshal(combat.PlayerProfile{Formation: carried.Formation})
	if err != nil {
		t.Fatal(err)
	}
	stepSpatialCampaign(t, destination, netcode.TickInput{Tick: 1,
		Seats: []netcode.SeatChange{{Actor: 1, Join: true, Initial: profile}}})
	arrived := destination.state.Seats[1].fighter()
	if arrived.Health != 191 || arrived.Ready[strike.Kind] != 13 || arrived.Ready[fast.Kind] != 4 {
		t.Fatalf("passage did not carry the original fighter's health and separate waits over the clock change: %+v", arrived)
	}
	player.Position = &netcode.SpatialPosition{X: 500, Y: 20_000}
	stepSpatialCampaign(t, world, netcode.TickInput{Tick: 5, Players: []netcode.PlayerInput{player}})
	frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 300, Players: []netcode.PlayerInput{player}})
	if len(world.active) != 0 || combat.ReadView(dungeonFighter(t, frame, 1)).Health != 191 {
		t.Fatal("a distant guard continued attacking")
	}
}

func TestSpatialFighterCastsAllThreeRangedSkillsWithSeparateCooldowns(t *testing.T) {
	layout := spatialCampaignLayout(t)
	world := openSpatialCampaign(t, layout)
	actions := []uint32{exploration.OrdinaryArrowAction, exploration.ChargedArrowAction, exploration.BurstAction}
	archer := combat.FormationMember{ID: "archer", Template: "archer", Profile: combat.PlayerProfile{
		ProjectileActions: actions, ProjectileDamageBonus: map[uint32]int32{actions[0]: 3, actions[1]: 5, actions[2]: 7},
	}}
	player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -400, Y: 4000}}
	frame := stepSpatialCampaign(t, world, netcode.TickInput{Tick: 1,
		Seats: []netcode.SeatChange{spatialCampaignJoin(t, archer.ID, archer)}, Players: []netcode.PlayerInput{player}})
	actor := dungeonFighter(t, frame, 1)
	aim := binary.LittleEndian.AppendUint32(nil, 1000)
	aim = binary.LittleEndian.AppendUint64(aim, 0)
	commands := make([]netcode.Command, len(actions))
	for i, action := range actions {
		commands[i] = netcode.Command{Actor: 1, ControlledActor: actor.ID, Sequence: uint64(i + 1), Kind: action, Payload: aim}
	}
	frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player}, Commands: commands})
	if !slices.Equal(frame.CommandApplied, []bool{true, true, true}) || len(world.state.Flights) != len(actions) {
		t.Fatalf("three distinct ranged skills did not launch in one tick: %+v", frame.CommandApplied)
	}
	for i, action := range actions {
		skill := layout.RangedSkills[action]
		flight := world.state.Flights[i]
		if flight.Action != action || flight.Damage != skill.Damage+archer.Profile.ActionDamageBonus(action) ||
			world.state.Seats[1].fighter().Ready[action] != 2+skill.CooldownTicks(world.TickRate()) {
			t.Fatalf("action %d lost its own damage or cooldown: %+v", action, flight)
		}
		commands[i].Sequence += uint64(len(actions))
	}
	frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 3, Players: []netcode.PlayerInput{player}, Commands: commands})
	if !slices.Equal(frame.CommandApplied, []bool{false, false, false}) {
		t.Fatalf("repeated inputs ignored skill cooldowns: %+v", frame.CommandApplied)
	}
}

func TestSpatialProjectileSweepsHeightBlockerAndKeepsOriginalCaster(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		name := "hit"
		if blocked {
			name = "thin-wall"
		}
		t.Run(name, func(t *testing.T) {
			layout := spatialCampaignLayout(t)
			if blocked {
				definition := *layout.Spatial
				definition.ProjectileBlockers = []spatial.Box{{
					Min: spatial.Point{X: 801, Y: 3800, Z: -300}, Max: spatial.Point{X: 805, Y: 5500, Z: 300},
				}}
				layout.Spatial = &definition
			}
			skill := layout.RangedSkills[exploration.ChargedArrowAction]
			skill.Hold = &combat.ChargeRules{Tiers: []combat.ChargeTier{{HoldMS: 50, CooldownMS: 8000, PowerPercent: 100}}}
			layout.RangedSkills[exploration.ChargedArrowAction] = skill
			world := openSpatialCampaign(t, layout)
			arrow := combat.FormationMember{ID: "archer", Template: "archer",
				Profile: combat.PlayerProfile{ProjectileActions: []uint32{exploration.ChargedArrowAction}, RangedDamageBonus: 15}}
			trial := combat.FormationMember{ID: "trial", Template: "trial"}
			player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -400, Y: 4000}}
			frame := stepSpatialCampaign(t, world, netcode.TickInput{Tick: 1,
				Seats: []netcode.SeatChange{spatialCampaignJoin(t, arrow.ID, arrow, trial)}, Players: []netcode.PlayerInput{player}})
			actor := dungeonFighter(t, frame, 1)
			aim := binary.LittleEndian.AppendUint32(nil, 1000)
			aim = binary.LittleEndian.AppendUint64(aim, 0)
			shot := netcode.Command{Actor: 1, ControlledActor: actor.ID, Sequence: 1, Kind: exploration.ChargedArrowAction,
				Payload: append(slices.Clone(aim), combat.ChargePress)}
			frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player}, Commands: []netcode.Command{shot}})
			if !frame.CommandApplied[0] || len(frame.RegionChanges) != 0 {
				t.Fatal("the accepted charge must wait for its release tick")
			}
			stepSpatialCampaign(t, world, netcode.TickInput{Tick: 3, Players: []netcode.PlayerInput{player}})
			stepSpatialCampaign(t, world, netcode.TickInput{Tick: 4, Players: []netcode.PlayerInput{player}})
			checkpoint, err := world.SaveReplayState()
			if err != nil {
				t.Fatal(err)
			}
			world = openSpatialCampaign(t, layout)
			if err := world.RestoreReplayState(checkpoint); err != nil {
				t.Fatal(err)
			}
			shot.Sequence, shot.Payload = 2, append(slices.Clone(aim), combat.ChargeRelease)
			leave := netcode.Command{Actor: 1, ControlledActor: actor.ID, Kind: combat.SwitchFighterAction, Payload: []byte{1}}
			frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: 5, Players: []netcode.PlayerInput{player},
				Commands: []netcode.Command{shot, leave}})
			if !frame.CommandApplied[0] || !frame.CommandApplied[1] {
				t.Fatal("the original caster did not release and switch")
			}
			record := frame.RegionChanges[0].Record
			if record.Collection != spatial.ProjectileCollection || len(record.Data) != spatial.ProjectileRecordBytes ||
				netcode.ActorID(binary.LittleEndian.Uint32(record.Data[44:])) != actor.ID || world.state.Flights[0].Damage != 70 {
				t.Fatalf("the resumed shot lost its trajectory or original caster: %+v", record)
			}
			checkpoint, err = world.SaveReplayState()
			if err != nil {
				t.Fatal(err)
			}
			world = openSpatialCampaign(t, layout)
			if err := world.RestoreReplayState(checkpoint); err != nil {
				t.Fatal(err)
			}
			baseline, err := world.InitialFrame()
			if err != nil || len(baseline.RegionChanges) != 1 || !bytes.Equal(baseline.RegionChanges[0].Record.Data, record.Data) {
				t.Fatal("a recovered flight did not seed the original authority trajectory")
			}
			for tick := netcode.Tick(6); tick < 14; tick++ {
				frame = stepSpatialCampaign(t, world, netcode.TickInput{Tick: tick, Players: []netcode.PlayerInput{player}})
				for _, event := range frame.Events {
					if event.Kind != spatial.ProjectileImpactEvent {
						continue
					}
					stop := projectile.StopReason(event.Payload[len(event.Payload)-2])
					if blocked && (stop != projectile.Blocked || world.health(1) != 45) ||
						!blocked && (stop != projectile.Hit || world.health(1) != 0 || event.Origin.Sequence != 2) ||
						world.health(0) != 45 {
						t.Fatalf("wrong swept impact: %+v, health %d/%d", event, world.health(0), world.health(1))
					}
					return
				}
			}
			t.Fatal("the server did not publish the projectile impact")
		})
	}
}

func TestSpatialFormationEditAndNextLivingSlot(t *testing.T) {
	world := openSpatialCampaign(t, spatialCampaignLayout(t))
	alpha, bravo, charlie := combat.FormationMember{ID: "a", Template: "starter"}, combat.FormationMember{ID: "b", Template: "starter"},
		combat.FormationMember{ID: "c", Template: "starter"}
	zero, injured := int32(0), int32(28)
	bravo.Profile.Health, charlie.Profile.Health = &zero, &injured
	frame := stepSpatialCampaign(t, world, netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{
		spatialCampaignJoin(t, bravo.ID, alpha, bravo, charlie)}})
	if got := combat.ReadView(dungeonFighter(t, frame, 1)).GetCharacterId(); got != charlie.ID {
		t.Fatalf("next living member = %s, want %s", got, charlie.ID)
	}
	edit := func(tick netcode.Tick, revision uint64, id string, members ...combat.FormationMember) netcode.RoomSignalResult {
		t.Helper()
		command := combat.FormationEdit{Phase: combat.FormationPrepare, Seat: 1, Token: "test-roster",
			Formation: combat.FormationAdmission{ID: id, Revision: revision, Active: members[0].ID, Members: members}}
		signal := func(at netcode.Tick) netcode.RoomSignalResult {
			payload, err := json.Marshal(command)
			if err != nil {
				t.Fatal(err)
			}
			frame := stepSpatialCampaign(t, world, netcode.TickInput{Tick: at,
				Signals: []netcode.RoomSignal{{Name: combat.EditFormationSignal, Payload: payload}}})
			return frame.SignalResults[0]
		}
		before := world.state.Seats[1].Formation.Revision
		prepared := signal(tick)
		if world.state.Seats[1].Formation.Revision != before {
			t.Fatal("prepare published an uncommitted revision")
		}
		if prepared.Rejected {
			return prepared
		}
		command.Phase, command.Formation.Active = combat.FormationApply, string(prepared.Payload)
		return signal(tick + 1)
	}
	if result := edit(2, 1, "other", alpha); !result.Rejected {
		t.Fatal("a still-withdrawing member must finish its exit")
	}
	if result := edit(33, 2, "other", alpha); result.Rejected || string(result.Payload) != alpha.ID {
		t.Fatal("out-of-combat switch to a saved formation was refused")
	}
	charlie.Profile.Health = nil // Simulate a stale vitals read while changing the active roster.
	if result := edit(35, 3, "other", charlie, alpha); result.Rejected || world.state.Seats[1].Formation.Bodies[0].Health != injured {
		t.Fatal("an in-room roster edit lost the parked fighter's health")
	}
	if result := edit(37, 2, "old", bravo); !result.Rejected {
		t.Fatal("an older lineup changed the current save revision")
	}
}

func TestSpatialCheckpointRestoresSharedMechanismProjection(t *testing.T) {
	layout := spatialCampaignLayout(t)
	door := spatial.Box{Min: spatial.Point{X: -16_900, Y: 3500, Z: -500}, Max: spatial.Point{X: -16_800, Y: 5500, Z: 500}}
	layout.WorldObjects = []exploration.WorldObject{{Key: "gate", Name: "Gate", Position: exploration.Point{X: -17_600},
		Height: 4000, Radius: 400, OpensVolume: &door}}
	world := openSpatialCampaign(t, layout)
	hero := combat.FormationMember{ID: "hero", Template: "starter"}
	player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -17_600, Y: 4000}}
	start := []byte("{}")
	stepSpatialCampaign(t, world, netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{spatialCampaignJoin(t, hero.ID, hero)},
		Players: []netcode.PlayerInput{player}, WorldState: &netcode.WorldStateInput{Revision: 1, Data: start}})
	opened := projectedMechanism(t, layout, "gate")
	frame := stepSpatialCampaign(t, world, netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player},
		WorldState: &netcode.WorldStateInput{Revision: 2, Data: opened}})
	if len(frame.RegionChanges) != 1 {
		t.Fatalf("activation should publish one graph-field change: %+v", frame.RegionChanges)
	}
	checkpoint, err := world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	restored := openSpatialCampaign(t, layout)
	if err := restored.RestoreReplayState(checkpoint); err != nil {
		t.Fatal(err)
	}
	baseline, err := restored.InitialFrame()
	if err != nil || !slices.ContainsFunc(baseline.RegionChanges, func(change netcode.RegionChange) bool {
		return change.Record.ID == frame.RegionChanges[0].Record.ID && bytes.Equal(change.Record.Data, frame.RegionChanges[0].Record.Data)
	}) {
		t.Fatalf("checkpoint lost the projected active field: %+v (%v)", baseline.RegionChanges, err)
	}
	player.Position.X = -16_000
	frame = stepSpatialCampaign(t, restored, netcode.TickInput{Tick: 3, Players: []netcode.PlayerInput{player}})
	if dungeonFighter(t, frame, 1).X != -16_000 {
		t.Fatal("the restored door closed before the next database projection")
	}
}
