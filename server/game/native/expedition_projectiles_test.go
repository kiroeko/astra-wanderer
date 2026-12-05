//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"google.golang.org/protobuf/proto"
)

func expeditionArrowPayload(revision uint32, aim projectile.Point) []byte {
	return projectile.AppendPoint(binary.LittleEndian.AppendUint32(nil, revision), aim)
}

func TestExpeditionBowPayloadKeepsDirectionAndRate(t *testing.T) {
	aim := func(x, z int32) []byte {
		return projectile.AppendPoint(nil, projectile.Point{X: x, Z: z})
	}
	for _, test := range []struct {
		rate  uint32
		speed int32
		aim   []byte
		step  projectile.Point
		good  bool
	}{
		{60, 24_000, aim(-3, 4), projectile.Point{X: -240, Z: 320}, true},
		{30, 24_000, aim(-3, 4), projectile.Point{X: -480, Z: 640}, true},
		{60, 36_000, aim(-3, 4), projectile.Point{X: -360, Z: 480}, true},
		{60, 24_000, aim(1, -1), projectile.Point{X: 282, Z: -282}, true},
		{60, 24_000, aim(0, 0), projectile.Point{}, false},
		{60, 24_000, aim(0, projectileAimLimit+1), projectile.Point{}, false},
		{60, 24_000, aim(-1, -1)[:7], projectile.Point{}, false},
		{0, 24_000, aim(1, 1), projectile.Point{}, false},
	} {
		if got, ok := expeditionProjectileVelocity(test.rate, test.speed, test.aim); got != test.step || ok != test.good {
			t.Fatalf("bow aim %x at %d Hz with speed %d: velocity %+v valid=%v, want %+v valid=%v", test.aim, test.rate, test.speed, got, ok, test.step, test.good)
		}
	}
}

func TestExpeditionArrowRecordAndAudience(t *testing.T) {
	arrow := expeditionProjectile{Flight: projectile.Flight{
		ID: 7, Owner: 1, Position: projectile.Point{X: -3, Z: 4}, Velocity: projectile.Point{X: 100}, ExpiresAt: 125,
	}, sequence: 13, basisTick: 120, origin: projectile.Point{X: -3, Z: 4}, published: projectile.Point{X: 97, Z: 4}, action: ExpeditionBow}
	change := arrow.regionRecord()
	if change.Record.Collection != projectile.Collection || change.Record.ID != "7" || change.X != 97 ||
		change.Z != 4 || len(change.Record.Data) != projectile.RecordBytes || binary.LittleEndian.Uint64(change.Record.Data) != 120 ||
		binary.LittleEndian.Uint64(change.Record.Data[8:]) != 125 ||
		int32(binary.LittleEndian.Uint32(change.Record.Data[16:])) != -3 ||
		int32(binary.LittleEndian.Uint32(change.Record.Data[24:])) != 100 ||
		binary.LittleEndian.Uint32(change.Record.Data[32:]) != 1 || binary.LittleEndian.Uint64(change.Record.Data[36:]) != 13 ||
		binary.LittleEndian.Uint32(change.Record.Data[44:]) != ExpeditionBow {
		t.Fatalf("unexpected visible anchor: %+v", change)
	}

	e := &expedition{players: []netcode.ActorID{1, 2, 3}, fighters: []fighterView{{x: 2}, {x: 42}, {x: 105}}}
	grid := netcode.RecordGrid{CellSize: 10}
	path := projectile.Segment{From: projectile.Point{}, To: projectile.Point{X: 100}}
	result := projectile.Result{Path: path, Stop: projectile.Flying}
	event, ok := arrow.observerEvent(e, grid, result)
	if !ok || event.Kind != ExpeditionProjectileEvent || !event.Unreliable || event.AfterRecords ||
		len(event.Payload) != 25 || !slices.Equal(event.Recipients.Only, []netcode.ActorID{2}) {
		t.Fatalf("a same-tick passage must reach just its middle observer: %+v", event)
	}
	result.Stop, result.Target = projectile.Hit, ArenaNPC
	event, ok = arrow.observerEvent(e, grid, result)
	if !ok || event.Source != 0 || event.Target != 0 || event.Unreliable || !event.AfterRecords ||
		event.Payload[24] != byte(projectile.Hit) || !slices.Equal(event.Recipients.Only, []netcode.ActorID{1, 2, 3}) {
		t.Fatalf("an observed exit should be a reliable effect with no hidden actor dependency: %+v", event)
	}
	private := arrow.resultEvent(result)
	if private.Kind != ExpeditionProjectileResult || private.Source != 0 || private.Target != 0 ||
		len(private.Payload) != 13 || binary.LittleEndian.Uint32(private.Payload[8:]) != uint32(ArenaNPC) ||
		private.Origin == nil || private.Origin.Actor != 1 || private.Origin.Sequence != 13 ||
		!slices.Equal(private.Recipients.Only, []netcode.ActorID{1}) {
		t.Fatalf("authoritative hit result should go to the owner: %+v", private)
	}
}

func TestExpeditionOrdinaryArrowDealsDamageWithoutChargedSkill(t *testing.T) {
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.Guards = []exploration.Point{{X: 1_600, Z: layout.Camp.Z}}
	world := residencyWorld(t, expeditionLibrary(t), layout)
	const player netcode.ActorID = 1
	input := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player, Join: true}},
		Players: []netcode.PlayerInput{{Actor: player, Observing: true}}}
	frame := residencyStep(t, world, input)
	revision := residencyActor(t, frame, player).MotionRevision
	input.Seats = nil
	guardHealth := func(frame netcode.Frame) int32 {
		t.Helper()
		var view combat.View
		actor := residencyActor(t, frame, ArenaNPC)
		if err := proto.Unmarshal(actor.Data, &view); err != nil {
			t.Fatal(err)
		}
		return view.Health
	}
	if got := guardHealth(frame); got != 50 {
		t.Fatalf("test guard HP: got %d, want 50", got)
	}
	cast := func(kind uint32, sequence uint64, revision uint32, aim projectile.Point) netcode.Command {
		return netcode.Command{Actor: player, Kind: kind, Sequence: sequence, Payload: expeditionArrowPayload(revision, aim)}
	}
	aim := projectile.Point{X: 1}
	input.Commands = []netcode.Command{cast(ExpeditionChargedBow, 1, revision, aim),
		cast(ExpeditionBow, 2, revision+1, aim), cast(ExpeditionBow, 3, revision, projectile.Point{})}
	frame = residencyStep(t, world, input)
	if !slices.Equal(frame.CommandApplied, []bool{false, false, false}) || len(world.projectiles.flights) != 0 {
		t.Fatalf("invalid or unauthorized shots launched: %+v", frame.CommandApplied)
	}
	for index, want := range []int32{26, 2, 0} {
		sequence := uint64(4 + index)
		input.Commands = []netcode.Command{cast(ExpeditionBow, sequence, revision, aim)}
		frame := residencyStep(t, world, input)
		if !slices.Equal(frame.CommandApplied, []bool{true}) {
			t.Fatalf("ordinary shot %d rejected: %+v", index+1, frame.CommandApplied)
		}
		nextReady := world.tick + netcode.Tick(world.TickRate())
		input.Commands = nil
		hit := false
		for world.tick < nextReady-1 {
			frame = residencyStep(t, world, input)
			for _, event := range frame.Events {
				if event.Kind != ExpeditionProjectileResult {
					continue
				}
				if hit || event.Origin == nil || event.Origin.Sequence != sequence || len(event.Payload) != 13 ||
					binary.LittleEndian.Uint32(event.Payload[8:]) != uint32(ArenaNPC) || event.Payload[12] != byte(projectile.Hit) {
					t.Fatalf("unexpected result for shot %d: %+v", index+1, event)
				}
				hit = true
			}
		}
		if got := guardHealth(frame); !hit || got != want {
			t.Fatalf("shot %d hit=%t and guard HP=%d, want hit and HP=%d", index+1, hit, got, want)
		}
	}
}

func TestExpeditionArrowKeepsGrowthDamageAfterRestore(t *testing.T) {
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.Guards = []exploration.Point{{X: 1_600, Z: layout.Camp.Z}}
	lib := expeditionLibrary(t)
	world := residencyWorld(t, lib, layout)
	input := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: 1, Join: true,
		Initial: []byte(`{"ranged_damage_bonus":6,"projectile_actions":[8,9],"projectile_damage_bonus":{"8":8}}`)}},
		Players: []netcode.PlayerInput{{Actor: 1, Observing: true}}}
	frame := residencyStep(t, world, input)
	actor := residencyActor(t, frame, 1)
	if skills := combat.ReadView(actor).GetProjectileSkills(); len(skills) != 2 || skills[0].GetDamage() != 38 || skills[1].GetDamage() != 61 {
		t.Fatalf("prediction damage was not resolved per skill: %v", skills)
	}
	input.Seats = nil
	input.Commands = []netcode.Command{{Actor: 1, Kind: ExpeditionBow, Sequence: 1,
		Payload: expeditionArrowPayload(actor.MotionRevision, projectile.Point{X: 1})}}
	frame = residencyStep(t, world, input)
	if !slices.Equal(frame.CommandApplied, []bool{true}) {
		t.Fatal("the admitted actor could not launch its arrow")
	}
	saved, err := world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	resumed := residencyWorld(t, lib, layout)
	if err := resumed.RestoreReplayState(saved); err != nil {
		t.Fatal(err)
	}
	input.Commands = nil
	for range 3 {
		frame = residencyStep(t, resumed, input)
	}
	if view := combat.ReadView(residencyActor(t, frame, ArenaNPC)); view.Health != 12 {
		t.Fatalf("restored arrow did not deal 24 base + 6 general + 8 skill damage: %d HP", view.Health)
	}
}

func TestExpeditionDetachedArrowHitsAfterRestoreAndSeatReuse(t *testing.T) {
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.Guards = []exploration.Point{{X: 1_600, Z: layout.Camp.Z}}
	lib := expeditionLibrary(t)
	world := residencyWorld(t, lib, layout)
	frame := residencyStep(t, world, netcode.TickInput{Seats: []netcode.SeatChange{
		{Actor: 1, Join: true, Initial: []byte(`{"ranged_damage_bonus":26}`)}}, Players: []netcode.PlayerInput{{Actor: 1, Observing: true}}})
	shot := netcode.Command{Actor: 1, Kind: ExpeditionBow, Sequence: 1,
		Payload: expeditionArrowPayload(residencyActor(t, frame, 1).MotionRevision, projectile.Point{X: 1})}
	frame = residencyStep(t, world, netcode.TickInput{Players: []netcode.PlayerInput{{Actor: 1, Observing: true}}, Commands: []netcode.Command{shot}})
	if !frame.CommandApplied[0] {
		t.Fatal("the shooter could not launch an arrow")
	}
	frame = residencyStep(t, world, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: 1}}})
	if !frame.PendingWorldWork {
		t.Fatal("a vacancy could retire the source map before the arrow stops")
	}
	saved, err := world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	resumed := residencyWorld(t, lib, layout)
	if err := resumed.RestoreReplayState(saved); err != nil {
		t.Fatal(err)
	}
	seed, err := resumed.InitialFrame()
	if err != nil || !seed.PendingWorldWork || len(seed.RegionChanges) != 1 {
		t.Fatalf("recovery lost the detached flight: %+v %v", seed, err)
	}
	observers := []netcode.PlayerInput{{Actor: 2, Observing: true}}
	frame = residencyStep(t, resumed, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: 2, Join: true}}, Players: observers})
	for range 3 {
		for _, event := range frame.Events {
			if event.Kind == ArenaHitEvent && event.Target == ArenaNPC {
				if event.Source != 1 || event.Value != 50 || frame.PendingWorldWork {
					t.Fatalf("seat reuse changed source, damage, or flight lifetime: %+v", event)
				}
				return
			}
		}
		frame = residencyStep(t, resumed, netcode.TickInput{Players: observers})
	}
	t.Fatal("the detached arrow did not hit")
}

func TestExpeditionSupportsAuthorizedOrdinaryCadenceWithOverlappingFlights(t *testing.T) {
	layout := residencyLayout(0)
	layout.Blockers = nil
	skills := layout.ProjectileSkills()
	ordinary := skills[ExpeditionBow]
	ordinary.CooldownMS = 125
	skills[ExpeditionBow] = ordinary
	layout.RangedSkills = skills
	world := residencyWorld(t, expeditionLibrary(t), layout)
	const player netcode.ActorID = 1
	input := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player, Join: true}},
		Players: []netcode.PlayerInput{{Actor: player, Observing: true}}}
	joined := residencyStep(t, world, input)
	input.Seats = nil
	payload := expeditionArrowPayload(residencyActor(t, joined, player).MotionRevision, projectile.Point{X: 1})
	for index := range 6 {
		sequence := uint64(index + 1)
		input.Commands = []netcode.Command{{Actor: player, Kind: ExpeditionBow, Sequence: sequence, Payload: payload}}
		frame := residencyStep(t, world, input)
		if !slices.Equal(frame.CommandApplied, []bool{true}) || len(world.projectiles.flights) != min(index+1, 4) {
			t.Fatalf("configured shot %d at tick %d was throttled: decisions %v, live arrows %d", sequence, world.tick,
				frame.CommandApplied, len(world.projectiles.flights))
		}
		input.Commands = nil
		for range 7 {
			residencyStep(t, world, input)
		}
	}
}

func TestExpeditionDefersMeleeAndAnAuthoredProjectileUntilReady(t *testing.T) {
	const player, spell = netcode.ActorID(1), uint32(12)
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.Guards = []exploration.Point{{X: 1_600, Z: layout.Camp.Z}}
	layout.RangedSkills = exploration.RangedSkills{spell: {Key: "ember-bolt", RequiresGrant: true,
		Speed: 12_000, LifetimeMS: 500, CooldownMS: 125, Damage: 1}}
	w := residencyWorld(t, expeditionLibrary(t), layout)
	input := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player, Join: true, Initial: []byte(`{"projectile_actions":[12]}`)}},
		Players: []netcode.PlayerInput{{Actor: player, Observing: true}}}
	joined := residencyStep(t, w, input)
	actor := residencyActor(t, joined, player)
	if skills := combat.ReadView(actor).ProjectileSkills; len(skills) != 1 || skills[0].Action != spell {
		t.Fatalf("the authored skill was not projected: %+v", skills)
	}
	history := expeditionHistory{player: actor, ArenaNPC: residencyActor(t, joined, ArenaNPC)}
	advance := func(commands ...netcode.Command) netcode.Frame {
		t.Helper()
		input.Tick, input.Seats, input.Commands = w.tick+1, nil, commands
		frame, err := w.Step(input, history)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	spellCast := netcode.Command{Actor: player, Kind: spell, Sequence: 2,
		Payload: expeditionArrowPayload(actor.MotionRevision, projectile.Point{X: -1})}
	secondSpell := spellCast
	secondSpell.Sequence, secondSpell.BufferUntil = 3, 11
	melee := netcode.Command{Actor: player, Kind: ArenaMelee, Sequence: 1, ViewTick: w.tick,
		Payload: binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, actor.MotionRevision), uint32(ArenaNPC))}
	first := advance(melee, spellCast, secondSpell)
	if !slices.Equal(first.CommandApplied, []bool{true, true, false}) ||
		!slices.Equal(first.CommandDeferredUntil, []netcode.Tick{0, 0, 10}) {
		t.Fatalf("same-tick commands had the wrong result/buffer: %v %v", first.CommandApplied, first.CommandDeferredUntil)
	}
	ready := netcode.Tick(combat.ReadView(residencyActor(t, first, player)).AttackReadyTick)
	for w.tick < 9 {
		advance()
	}
	frame := advance(secondSpell)
	if !slices.Equal(frame.CommandApplied, []bool{true}) || len(w.projectiles.flights) != 2 ||
		w.projectiles.flights[1].sequence != secondSpell.Sequence || w.projectiles.flights[1].action != spell {
		t.Fatalf("queued authored projectile lost its original action: %+v", frame.CommandApplied)
	}
	for w.tick < ready-3 {
		advance()
	}
	melee.Sequence, melee.BufferUntil = 4, ready+1
	frame = advance(melee)
	if !slices.Equal(frame.CommandApplied, []bool{false}) || !slices.Equal(frame.CommandDeferredUntil, []netcode.Tick{ready}) {
		t.Fatalf("near-ready melee was not buffered: %v %v", frame.CommandApplied, frame.CommandDeferredUntil)
	}
	for w.tick < ready-1 {
		advance()
	}
	frame = advance(melee)
	if !slices.Equal(frame.CommandApplied, []bool{true}) || !slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
		return event.Kind == ArenaWindupEvent && event.Origin != nil && event.Origin.Sequence == melee.Sequence
	}) {
		t.Fatalf("buffered melee did not start once with its original sequence: %+v", frame)
	}
}

func TestExpeditionValidatesProjectileProvisioningForTheEffectiveSeatCount(t *testing.T) {
	layout := residencyLayout(0)
	layout.Capacity = 2
	layout.RecordGrid.MaxRecords = int32(layout.ProjectileSkills().ProjectileCapacity(layout.Capacity))
	world := residencyWorld(t, expeditionLibrary(t), layout)
	config := netcode.DefaultRoomConfig()
	if err := world.ConfigureRoom(config); err == nil || !strings.Contains(err.Error(), "regional record budget") {
		t.Fatalf("an eight-seat room started with a two-seat projectile budget: %v", err)
	}
	config.MaxPlayers = layout.Capacity
	if err := world.ConfigureRoom(config); err != nil {
		t.Fatalf("the authored two-seat projectile budget was rejected: %v", err)
	}
}

func TestExpeditionRangedSkillsKeepEightSeatsIndependentAcrossCheckpoint(t *testing.T) {
	const seats = 8
	layout := residencyLayout(0)
	layout.Bounds.Max.X = 160_000
	layout.Blockers = nil
	layout.Guards = []exploration.Point{{X: 80_000, Z: 2_000}}
	lib := expeditionLibrary(t)
	world, restored := residencyWorld(t, lib, layout), residencyWorld(t, lib, layout)
	var input netcode.TickInput
	for index := range seats {
		actor := netcode.ActorID(index + 1)
		input.Seats = append(input.Seats, netcode.SeatChange{Actor: actor, Join: true, Initial: []byte(`{"projectile_actions":[9]}`)})
		input.Players = append(input.Players, netcode.PlayerInput{Actor: actor, Observing: true})
	}
	joined := residencyStep(t, world, input)
	input.Seats = nil
	commands := func(kind uint32, sequence uint64) []netcode.Command {
		var casts []netcode.Command
		for _, player := range input.Players {
			actor := residencyActor(t, joined, player.Actor)
			casts = append(casts, netcode.Command{Actor: player.Actor, Kind: kind, Sequence: sequence,
				Payload: expeditionArrowPayload(actor.MotionRevision, projectile.Point{X: 1})})
		}
		return casts
	}
	assertAccepted := func(frame netcode.Frame, want bool) {
		t.Helper()
		if len(frame.CommandApplied) != seats || slices.Contains(frame.CommandApplied, !want) {
			t.Fatalf("ranged skills applied at tick %d: %v, want %d results equal to %v", world.tick, frame.CommandApplied, seats, want)
		}
	}
	launches := func(frame netcode.Frame, tick, lifetime netcode.Tick, sequence uint64) int {
		t.Helper()
		seen := make(map[uint32]bool)
		for _, change := range frame.RegionChanges {
			payload := change.Record.Data
			if change.Remove || change.Record.Collection != projectile.Collection ||
				len(payload) != projectile.RecordBytes || binary.LittleEndian.Uint64(payload[36:]) != sequence ||
				binary.LittleEndian.Uint64(payload) != uint64(tick) {
				continue
			}
			owner := binary.LittleEndian.Uint32(payload[32:])
			if owner == 0 || owner > seats || seen[owner] || binary.LittleEndian.Uint64(payload) != uint64(tick) ||
				binary.LittleEndian.Uint64(payload[8:]) != uint64(tick+lifetime) {
				t.Fatalf("invalid or duplicate launch for seat %d at tick %d: %x", owner, tick, payload)
			}
			seen[owner] = true
		}
		return len(seen)
	}
	input.Commands = commands(ExpeditionChargedBow, 1)
	for i := range input.Commands {
		input.Commands[i].Payload = append(input.Commands[i].Payload, combat.ChargePress)
	}
	frame := residencyStep(t, world, input)
	assertAccepted(frame, true)
	start := world.tick
	rate := netcode.Tick(world.TickRate())
	if launches(frame, start, 6*rate, 1) != 0 {
		t.Fatal("charging immediately created a projectile")
	}
	input.Commands = commands(ExpeditionChargedBow, 2)
	assertAccepted(residencyStep(t, world, input), false)
	input.Commands = nil
	for world.tick < start+rate/2 {
		frame = residencyStep(t, world, input)
		if launches(frame, world.tick, 6*rate, 1) != 0 {
			t.Fatal("an arrow launched before charging finished")
		}
	}
	image, err := world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := restored.RestoreReplayState(image); err != nil {
		t.Fatal(err)
	}
	baseline, err := restored.InitialFrame()
	if err != nil {
		t.Fatal(err)
	}
	var view combat.View
	actor := residencyActor(t, baseline, input.Players[0].Actor)
	if err := proto.Unmarshal(actor.Data, &view); err != nil || !slices.ContainsFunc(view.Charges, func(hold *combat.ChargeView) bool {
		return hold.Action == ExpeditionChargedBow && hold.NextTierTick == uint64(start+rate)
	}) {
		t.Fatalf("restored actor lost access to its charged skill: %v", err)
	}
	release := start + rate + 5
	for world.tick < release-1 {
		frame = residencyStep(t, world, input)
		if got := residencyStep(t, restored, input); !reflect.DeepEqual(frame, got) {
			t.Fatalf("restored charge diverged from original at tick %d", world.tick)
		}
		if len(world.projectiles.flights) != 0 {
			t.Fatalf("a held projectile launched at tick %d", world.tick)
		}
	}
	input.Commands = commands(ExpeditionChargedBow, 8)
	for i := range input.Commands {
		input.Commands[i].Payload = append(input.Commands[i].Payload, combat.ChargeRelease)
	}
	frame = residencyStep(t, world, input)
	assertAccepted(frame, true)
	if got := residencyStep(t, restored, input); !reflect.DeepEqual(frame, got) || launches(frame, world.tick, 6*rate, 8) != seats {
		t.Fatal("the recovered held arrows did not launch on the explicit release")
	}
	if got := len(world.projectiles.flights); got != seats {
		t.Fatalf("concurrent charged arrows: got %d, want %d", got, seats)
	}
	input.Commands = commands(ExpeditionBow, 3)
	frame = residencyStep(t, world, input)
	assertAccepted(frame, true)
	ordinary := world.tick
	if got := launches(frame, ordinary, rate/2, 3); got != seats || len(world.projectiles.flights) != 2*seats {
		t.Fatalf("ordinary arrows could not coexist with charged arrows: launches %d flights %d", got, len(world.projectiles.flights))
	}
	input.Commands = commands(ExpeditionBow, 4)
	assertAccepted(residencyStep(t, world, input), false)
	input.Commands = nil
	for world.tick < ordinary+rate-1 {
		residencyStep(t, world, input)
	}
	input.Commands = commands(ExpeditionBow, 5)
	frame = residencyStep(t, world, input)
	assertAccepted(frame, true)
	if got := launches(frame, world.tick, rate/2, 5); got != seats {
		t.Fatalf("ordinary cooldown did not reopen for all seats: %d launches", got)
	}
	input.Commands = nil
	for world.tick < release+8*rate-2 {
		residencyStep(t, world, input)
	}
	input.Commands = commands(ExpeditionChargedBow, 6)
	assertAccepted(residencyStep(t, world, input), false)
	input.Commands = commands(ExpeditionChargedBow, 7)
	assertAccepted(residencyStep(t, world, input), true)
}
