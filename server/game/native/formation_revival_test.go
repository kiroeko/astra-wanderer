//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionBeaconRestoresOnlyOccupyingFormation(t *testing.T) {
	lib := expeditionLibrary(t)
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.RevivalPoints = []exploration.RevivalPoint{{Key: "camp", Position: layout.Camp, Radius: 150}}
	cfg := netcode.DefaultRoomConfig()
	cfg.MaxPlayers = 2
	newWorld := func() *formationExpedition {
		t.Helper()
		world, err := lib.NewFormationExpedition(&layout)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = world.Close() })
		w := world.(*formationExpedition)
		if err := w.ConfigureRoom(cfg); err != nil {
			t.Fatal(err)
		}
		return w
	}
	profile := func(spawn exploration.Point) []byte {
		t.Helper()
		hurt, down, almostFull := int32(50), int32(0), int32(195)
		data, err := json.Marshal(combat.PlayerProfile{Spawn: &spawn, Formation: &combat.FormationAdmission{
			ID: "team", Active: "alpha", Members: []combat.FormationMember{
				{ID: "alpha", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true, Health: &hurt}},
				{ID: "bravo", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true, Health: &down}},
				{ID: "charlie", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true, Health: &almostFull}},
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	world := newWorld()
	step := func(input netcode.TickInput) netcode.Frame {
		t.Helper()
		input.Tick = world.tick + 1
		input.Players = []netcode.PlayerInput{{Actor: 1, Observing: true}, {Actor: 2, Observing: true}}
		frame, err := world.Step(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	stats := func(frame netcode.Frame, seat netcode.ActorID) (netcode.ActorState, combat.FormationProgress) {
		t.Helper()
		index := slices.IndexFunc(frame.Actors, func(actor netcode.ActorState) bool { return actor.ControlledBy == seat })
		if index < 0 {
			t.Fatalf("seat %d has no controlled actor", seat)
		}
		actor := frame.Actors[index]
		var state combat.FormationProgress
		if err := json.Unmarshal(actor.SeatData, &state); err != nil {
			t.Fatal(err)
		}
		return actor, state
	}
	step(netcode.TickInput{InitialWorldData: exploration.EncodeRoomStart(exploration.WorldRank{Revision: 2, Level: 2}, nil),
		Seats: []netcode.SeatChange{{Actor: 1, Join: true, Initial: profile(layout.Camp)},
			{Actor: 2, Join: true, Initial: profile(exploration.Point{X: -1_000})}}})
	_, before := stats(step(netcode.TickInput{}), 1)
	if before.Health["alpha"] != 50 || before.Health["bravo"] != 0 {
		t.Fatalf("the locked beacon affected the formation: %+v", before.Health)
	}
	unlocked, err := exploration.UnlockRevivalPoint([]byte("{}"), layout.Key, "camp", time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	frame := step(netcode.TickInput{WorldState: &netcode.WorldStateInput{Revision: 1, Data: unlocked}})
	active, inside := stats(frame, 1)
	_, outside := stats(frame, 2)
	if inside.Health["alpha"] != 200 || inside.Health["bravo"] != 200 || inside.Health["charlie"] != 200 ||
		combat.ReadView(active).GetHealth() != 200 || outside.Health["alpha"] != 50 || outside.Health["bravo"] != 0 {
		t.Fatalf("wrong immediate recovery: in beacon %+v, outside %+v", inside.Health, outside.Health)
	}
	checkpoint, err := world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	world = newWorld()
	if err := world.RestoreReplayState(checkpoint); err != nil {
		t.Fatal(err)
	}
	frame = step(netcode.TickInput{Commands: []netcode.Command{{Actor: 1, ControlledActor: active.ID,
		Sequence: 1, Kind: combat.SwitchFighterAction, Payload: []byte{1}}}})
	revived, state := stats(frame, 1)
	if !frame.CommandApplied[0] || state.Active != "bravo" || combat.ReadView(revived).GetHealth() != 200 {
		t.Fatalf("recovered roster member could not take control: %+v", state)
	}
}

func TestSpatialBeaconsRespectHeightAndWithdrawingBody(t *testing.T) {
	layout := spatialCampaignLayout(t)
	layout.RevivalPoints = []exploration.RevivalPoint{{Key: "upper", Position: exploration.Point{X: -17_600},
		Height: 4_000, Radius: 300, Automatic: true}}
	w := openSpatialCampaign(t, layout)
	hurt := int32(40)
	member := func(id string) combat.FormationMember {
		return combat.FormationMember{ID: id, Template: "starter", Profile: combat.PlayerProfile{Health: &hurt}}
	}
	player := netcode.PlayerInput{Actor: 1, Observing: true, Position: &netcode.SpatialPosition{X: -17_600}}
	frame := stepSpatialCampaign(t, w, netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{
		spatialCampaignJoin(t, "a", member("a"), member("b"))}, Players: []netcode.PlayerInput{player}})
	a := dungeonFighter(t, frame, 1)
	if combat.ReadView(a).GetHealth() != hurt {
		t.Fatal("a beacon affected the floor below it")
	}
	stepSpatialCampaign(t, w, netcode.TickInput{Tick: 2, Players: []netcode.PlayerInput{player},
		Commands: []netcode.Command{{Actor: 1, ControlledActor: a.ID, Kind: combat.SwitchFighterAction, Payload: []byte{1}}}})
	player.Position = &netcode.SpatialPosition{X: -17_600, Y: 4_000}
	stepSpatialCampaign(t, w, netcode.TickInput{Tick: 3, Players: []netcode.PlayerInput{player}})
	f := w.state.Seats[1].Formation
	if f.Active != 1 || f.Bodies[1].Health != f.Bodies[1].MaxHealth || f.Bodies[0].Health != hurt {
		t.Fatalf("wrong bodies healed on changing floors: %+v", f.Bodies)
	}
	stepSpatialCampaign(t, w, netcode.TickInput{Tick: f.Bodies[0].WithdrawUntil, Players: []netcode.PlayerInput{player}})
	if f.Bodies[0].Actor != 0 || f.Bodies[0].Health != f.Bodies[0].MaxHealth ||
		!layout.MonsterExcluded(spatial.Point(*player.Position), w.state.Seats[1].Space, nil) {
		t.Fatal("the withdrawn body did not heal once it reached the bench")
	}
}
