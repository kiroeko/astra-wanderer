//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"google.golang.org/protobuf/proto"
)

func TestSpatialMeleeSamplesOnlyOverlappingUnobstructedTargets(t *testing.T) {
	for _, test := range []struct {
		name string
		wall *spatial.Box
		hits int
	}{
		{name: "two targets", hits: 2},
		{name: "wall", wall: &spatial.Box{Min: spatial.Point{X: 900, Y: -200, Z: -1000}, Max: spatial.Point{X: 1000, Y: 4000, Z: 1000}}},
		{name: "edge exposed", wall: &spatial.Box{Min: spatial.Point{X: 900, Y: -200, Z: -70}, Max: spatial.Point{X: 1000, Y: 4000, Z: 70}}, hits: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			layout := spatialCampaignLayout(t)
			layout.Spatial.Simulation.Regions[0].Guards = []spatial.Guard{
				{Position: spatial.Point{X: 1500, Z: -100}, Health: 45, Strike: &spatial.GuardStrike{Range: 1, CooldownMS: 100}},
				{Position: spatial.Point{X: 1500, Z: 100}, Health: 45, Strike: &spatial.GuardStrike{Range: 1, CooldownMS: 100}},
			}
			if test.wall != nil {
				layout.Spatial.MeleeBlockers = []spatial.Box{*test.wall}
			}
			w := openSpatialCampaign(t, layout)
			player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: 500}}
			profile := combat.PlayerProfile{Element: combat.AttackElement_ATTACK_ELEMENT_FIRE}
			join := spatialCampaignJoin(t, "pilot", combat.FormationMember{ID: "pilot", Template: "starter", Profile: profile})
			frame := stepSpatialCampaign(t, w, netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{join}, Players: []netcode.PlayerInput{player}})
			actor := dungeonFighter(t, frame, 1).ID
			frame = stepSpatialCampaign(t, w, netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player},
				Commands: []netcode.Command{{Actor: 1, ControlledActor: actor, Kind: combat.MeleeAction, Sequence: 10, Payload: []byte{1}}}})
			if !frame.CommandApplied[0] || len(frame.Events) != 1 {
				t.Fatalf("wrong effects for the cast: %+v", frame.Events)
			}
			event := frame.Events[0]
			if test.hits == 0 {
				if event.Kind == ArenaHitEvent || w.health(0) != 45 || w.health(1) != 45 {
					t.Fatalf("wall allowed a hit: %+v", event)
				}
				return
			}
			var details combat.HitDetails
			if event.Kind != ArenaHitEvent || event.Value != 15 || event.Origin == nil || event.Origin.Sequence != 10 ||
				proto.Unmarshal(event.Payload, &details) != nil || details.GetElement() != profile.Element || details.GetAction() != combat.MeleeAction ||
				len(details.GetAdditionalTargets()) != test.hits-1 || details.GetAdditionalTargets()[0].GetDamage() != 15 ||
				w.health(0) != 30 || w.health(1) != 30 {
				t.Fatalf("wrong authoritative damage and input identity: %+v, %v, hp %d/%d", event, &details, w.health(0), w.health(1))
			}
		})
	}
}

func TestSpatialGuardRanksOnEffectiveHitAndResetsAfterLosingFocus(t *testing.T) {
	layout := spatialCampaignLayout(t)
	rules := exploration.DefaultEncounterScaling()
	layout.EncounterScaling = &rules
	layout.Spatial.Simulation.Regions[0].Guards[0].Aggro = &spatial.GuardAggro{Mode: spatial.AggroProximity, Radius: 2300, LeashRadius: 2800}
	w := openSpatialCampaign(t, layout)
	hero := combat.FormationMember{ID: "pilot", Template: "starter"}
	one := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -400}}
	frame := stepSpatialCampaign(t, w, netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{spatialCampaignJoin(t, "pilot", hero)},
		Players: []netcode.PlayerInput{one}})
	if !w.guardThreatens(1) || w.state.GuardEncounters[0].Level != 0 {
		t.Fatal("proximity did not lock the player, or locked encounter scaling before a hit")
	}
	second := spatialCampaignJoin(t, "ally", combat.FormationMember{ID: "ally", Template: "starter"})
	second.Actor = 2
	two := netcode.PlayerInput{Actor: 2, Observing: true}
	one.Position.X = 500
	rank := func(level uint32) netcode.RoomSignal {
		return netcode.RoomSignal{Name: exploration.WorldRankSignal, Payload: (exploration.WorldRank{Revision: uint64(level), Level: level}).Encode()}
	}
	frame = stepSpatialCampaign(t, w, netcode.TickInput{Tick: 2, Seats: []netcode.SeatChange{second},
		Players: []netcode.PlayerInput{one, two}, Signals: []netcode.RoomSignal{rank(2)}})
	healthPercent, _ := rules.CombatPercent(2, 2)
	want := int32((45*int64(healthPercent) + 50) / 100)
	encounter := w.state.GuardEncounters[0]
	if encounter.Level != 2 || encounter.MaxHealth != want || combat.ReadView(dungeonFighter(t, frame, 1)).GetHealth() >= 200 {
		t.Fatalf("the first guard hit did not capture current rank and connected party size: %+v", encounter)
	}
	actor := dungeonFighter(t, frame, 1).ID
	strike := netcode.Command{Actor: 1, ControlledActor: actor, Kind: combat.MeleeAction, Payload: []byte{1}}
	stepSpatialCampaign(t, w, netcode.TickInput{Tick: 3, Players: []netcode.PlayerInput{one, two},
		Signals: []netcode.RoomSignal{rank(3)}, Commands: []netcode.Command{strike}})
	if w.state.GuardEncounters[0] != encounter || w.health(0) >= want {
		t.Fatal("a later player hit changed a locked encounter")
	}
	one.Position.X = -2400
	stepSpatialCampaign(t, w, netcode.TickInput{Tick: 4, Players: []netcode.PlayerInput{one, two}})
	if w.guardThreatens(1) || w.health(0) != 45 || w.state.GuardEncounters[0].Level != 0 {
		t.Fatal("the guard did not immediately clear aggro and restore its authored health")
	}
	one.Position.X = -400
	stepSpatialCampaign(t, w, netcode.TickInput{Tick: 30, Players: []netcode.PlayerInput{one},
		Commands: []netcode.Command{strike}})
	if w.state.GuardEncounters[0].Level != 3 || !w.guardThreatens(1) {
		t.Fatal("the next effective player hit did not create a new encounter")
	}
}

func TestSpatialOutsideAggroHitKeepsGrowthAvailableAndGrantsNoAffinity(t *testing.T) {
	layout := spatialCampaignLayout(t)
	rules := exploration.DefaultEncounterScaling()
	layout.EncounterScaling = &rules
	guard := &layout.Spatial.Simulation.Regions[0].Guards[0]
	guard.Aggro = &spatial.GuardAggro{Mode: spatial.AggroRetaliate, Radius: 1000, LeashRadius: 2000}
	guard.Key = "neutral"
	layout.GuardAffinityExperience = map[string]int64{"neutral": 99}
	w := openSpatialCampaign(t, layout)
	player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -400}}
	hero := combat.FormationMember{ID: "pilot", Template: "starter", Profile: combat.PlayerProfile{RangedDamageBonus: 100}}
	frame := stepSpatialCampaign(t, w, netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{spatialCampaignJoin(t, "pilot", hero)},
		Players: []netcode.PlayerInput{player}})
	aim := binary.LittleEndian.AppendUint32(nil, 1000)
	aim = binary.LittleEndian.AppendUint64(aim, 0)
	shoot := netcode.Command{Actor: 1, ControlledActor: dungeonFighter(t, frame, 1).ID, Kind: exploration.OrdinaryArrowAction, Payload: aim}
	frame = stepSpatialCampaign(t, w, netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player}, Commands: []netcode.Command{shoot}})
	if !frame.CommandApplied[0] {
		t.Fatal("the long-range attack did not launch")
	}
	for tick := netcode.Tick(3); tick < 16; tick++ {
		frame = stepSpatialCampaign(t, w, netcode.TickInput{Tick: tick, Players: []netcode.PlayerInput{player}})
		rewards, err := layout.ResolveGuardRewards(netcode.RoomEvents{Room: "trial", Epoch: 1, Tick: tick, OccurredAt: time.Unix(5, 0),
			Members: []netcode.RoomMember{{Principal: "pilot", Actor: 1, State: netcode.MemberConnected}}, Events: frame.Events}, ArenaDefeatedEvent)
		if err != nil {
			t.Fatal(err)
		}
		if len(rewards.Defeats) == 0 {
			continue
		}
		defeat := rewards.Defeats[0]
		if w.guardThreatens(1) || w.state.GuardEncounters[0].Level != 1 || len(defeat.Contributors) != 1 ||
			len(defeat.Rosters) != 1 || len(defeat.Rosters[0].Characters) != 0 {
			t.Fatalf("a distant kill changed combat or gave affinity: %+v", defeat)
		}
		command, _ := json.Marshal(combat.GrowthCommand{Seat: 1, Phase: "prepare", Token: "outside"})
		frame = stepSpatialCampaign(t, w, netcode.TickInput{Tick: tick + 1, Players: []netcode.PlayerInput{player},
			Signals: []netcode.RoomSignal{{Name: combat.GrowthSignal, Payload: command}}})
		if frame.SignalResults[0].Rejected {
			t.Fatal("growth was refused after a hit outside all aggro ranges")
		}
		return
	}
	t.Fatal("the distant shot did not defeat the neutral guard")
}

func TestSpatialGuardCannotPursueAcrossSeparateMonsterExclusionZone(t *testing.T) {
	layout := spatialCampaignLayout(t)
	layout.MonsterExclusionZones = []exploration.MonsterExclusionZone{{Position: exploration.Point{}, Radius: 450}}
	guard := &layout.Spatial.Simulation.Regions[0].Guards[0]
	guard.Aggro = &spatial.GuardAggro{Mode: spatial.AggroProximity, Radius: 4500, LeashRadius: 5000, MoveSpeed: 12000}
	guard.Strike = &spatial.GuardStrike{Damage: 20, Range: 500, CooldownMS: 200}
	w := openSpatialCampaign(t, layout)
	hero := combat.FormationMember{ID: "pilot", Template: "starter"}
	player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -2000}}
	stepSpatialCampaign(t, w, netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{spatialCampaignJoin(t, "pilot", hero)},
		Players: []netcode.PlayerInput{player}})
	for tick := netcode.Tick(2); tick <= 25; tick++ {
		stepSpatialCampaign(t, w, netcode.TickInput{Tick: tick, Players: []netcode.PlayerInput{player}})
	}
	if position := w.guardPosition(0); position.X <= 450 || position.X >= 1500 || !w.guardThreatens(1) {
		t.Fatalf("the pursuing guard passed through the exclusion zone or never moved: %+v", position)
	}
	player.Position.X = 0
	frame := stepSpatialCampaign(t, w, netcode.TickInput{Tick: 26, Players: []netcode.PlayerInput{player}})
	if w.guardThreatens(1) || combat.ReadView(dungeonFighter(t, frame, 1)).GetHealth() != 200 {
		t.Fatal("the guard kept its target or hit through the independent protection")
	}
}
