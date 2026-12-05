//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	ArenaRuleset                 = "arena/v1"
	ArenaMelee                   = combat.MeleeAction
	ArenaAttackBuff              = combat.AttackBuffAction
	ArenaRestart                 = 3
	ArenaNPC                     = combat.FirstGuardActor
	ArenaPlayerCapacity          = 2
	ArenaWindupEvent             = 1
	ArenaHitEvent                = 2
	ArenaMissedEvent             = 3
	ArenaDefeatedEvent           = 4
	ArenaAttackBuffStatus uint32 = 1 // Public status ID from the simulation's attack buff definition.
)

type fighterView struct {
	x, z, speed, health, maxHealth int32
	attackBuffTicksLeft            uint32
	impactTick, readyTick          netcode.Tick
	attackDamage, attackRange      int32
	attackWindupTicks              uint32
	focusTargetPlusOne             uint32
}

type arenaEvent struct {
	kind, source, target uint32
	value                int32
}

type arenaFrame struct {
	players [ArenaPlayerCapacity]fighterView
	npc     fighterView
	applied [ArenaPlayerCapacity]uint32
	count   uint32
	events  [12]arenaEvent
}

type playerCommand struct {
	x, z    int32
	actions uint32
}

type nativePlayerProfile struct {
	fields                          uint32
	x, z                            int32
	maxHealth, speed, damage, reach int32
}

const nativeProfilePosition = 1

func decodePlayerProfile(data []byte) (nativePlayerProfile, combat.PlayerProfile, error) {
	var profile combat.PlayerProfile
	if len(data) != 0 {
		if err := json.Unmarshal(data, &profile); err != nil {
			return nativePlayerProfile{}, combat.PlayerProfile{}, err
		}
	}
	if err := profile.Validate(); err != nil {
		return nativePlayerProfile{}, combat.PlayerProfile{}, err
	}
	profile.Attributes = profile.Attributes.Effective()
	return encodeNativeProfile(profile), profile, nil
}

func encodeNativeProfile(profile combat.PlayerProfile) nativePlayerProfile {
	raw := nativePlayerProfile{}
	if profile.Spawn != nil {
		raw.fields |= nativeProfilePosition
		raw.x, raw.z = profile.Spawn.X, profile.Spawn.Z
	}
	for index, field := range []struct{ value, destination *int32 }{
		{profile.Attributes.MaxHealth, &raw.maxHealth},
		{profile.Attributes.MoveSpeed, &raw.speed},
		{profile.Attributes.Damage, &raw.damage},
		{profile.Attributes.Range, &raw.reach},
	} {
		if field.value != nil {
			raw.fields |= 1 << (index + 1)
			*field.destination = *field.value
		}
	}
	raw.damage = min(1_000_000, raw.damage+profile.MeleeDamageBonus)
	return raw
}

type arena struct {
	lib        *Library
	rate       uint32
	handle     uintptr
	players    [ArenaPlayerCapacity]netcode.ActorID
	profiles   [ArenaPlayerCapacity]nativePlayerProfile
	origin     netcode.Tick
	tick       netcode.Tick
	revision   uint32
	attributes arenaAttributeProjection
}

// NewArena constructs a C++ combat prototype with up to two player seats and one NPC.
func (lib *Library) NewArena(initial []byte) (netcode.World, error) {
	var settings arenaInitial
	if len(initial) != 0 {
		if err := json.Unmarshal(initial, &settings); err != nil {
			return nil, fmt.Errorf("read arena initial data: %w", err)
		}
		if settings.AttributeView == nil {
			return nil, errors.New("arena initial data requires an attribute_view array")
		}
	}
	attributes, err := arenaAttributePlanFor(settings.AttributeView)
	if err != nil {
		return nil, err
	}
	world := &arena{lib: lib, rate: netcode.DefaultRoomConfig().TicksPerSecond, attributes: arenaAttributeProjection{plan: attributes}}
	if err := world.reset(); err != nil {
		return nil, err
	}
	return world, nil
}

func (a *arena) reset() error {
	handle := a.lib.createArena(a.rate)
	if handle == 0 {
		return errors.New("cannot create C++ arena")
	}
	for seat, player := range a.players {
		if player == 0 {
			continue
		}
		profile := a.profiles[seat]
		// An exercise reset keeps each person's base attributes and uses the
		// exercise's authored starting positions for the new round.
		profile.fields &^= nativeProfilePosition
		status := a.lib.spawnArenaPlayer(handle, seat, &profile)
		if status < 0 {
			a.lib.destroyWorld(handle)
			return errors.New("cannot restore a C++ arena seat")
		}
	}
	a.Close()
	a.handle = handle
	return nil
}

func (a *arena) TickRate() uint32 { return a.rate }

func (a *arena) SetTickRate(rate uint32) error {
	a.rate = rate
	return a.reset()
}

func (a *arena) Close() error {
	if a.handle != 0 {
		a.lib.destroyWorld(a.handle)
		a.handle = 0
	}
	return nil
}

func (a *arena) InitialFrame() (netcode.Frame, error) {
	raw, err := a.readFrame()
	if err != nil {
		return netcode.Frame{}, err
	}
	return a.frame(raw, nil)
}

func (a *arena) readFrame() (arenaFrame, error) {
	var raw arenaFrame
	if a.lib.readArena(a.handle, &raw) < 0 {
		return arenaFrame{}, errors.New("cannot read C++ arena")
	}
	return raw, nil
}

func (a *arena) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	a.tick = input.Tick
	for _, change := range input.Seats {
		if err := a.updateSeat(change, input.Tick); err != nil {
			return netcode.Frame{}, err
		}
	}
	playerCount := 0
	for _, player := range a.players {
		if player != 0 {
			playerCount++
		}
	}
	if len(input.Players) != playerCount {
		return netcode.Frame{}, errors.New("invalid Arena player count")
	}
	if playerCount == 0 {
		return a.InitialFrame()
	}
	var inputs [ArenaPlayerCapacity]playerCommand
	var seen [ArenaPlayerCapacity]bool
	for _, player := range input.Players {
		seat := slices.Index(a.players[:], player.Actor)
		if player.Actor == 0 || seat < 0 || seen[seat] {
			return netcode.Frame{}, errors.New("invalid Arena player input")
		}
		seen[seat] = true
		inputs[seat] = playerCommand{x: player.Move.X, z: player.Move.Z}
	}

	applied := make([]bool, len(input.Commands))
	if restarted, ok, err := a.tryRestart(input, applied); ok || err != nil {
		return restarted, err
	}

	first := [ArenaPlayerCapacity][2]int{{-1, -1}, {-1, -1}}
	for index, command := range input.Commands {
		seat := slices.Index(a.players[:], command.Actor)
		if command.Actor == 0 || seat < 0 || len(command.Payload) != 0 && !a.roundMatches(command.Payload) ||
			command.Kind != ArenaMelee && command.Kind != ArenaAttackBuff {
			continue
		}
		if inputs[seat].actions&command.Kind == 0 {
			inputs[seat].actions |= command.Kind
			first[seat][command.Kind-1] = index
		}
	}

	var raw arenaFrame
	if a.lib.stepArena(a.handle, &inputs, &raw) < 0 {
		return netcode.Frame{}, fmt.Errorf("C++ arena step failed at tick %d", input.Tick)
	}
	for seat, commands := range first {
		for flag, index := range commands {
			if index != -1 {
				applied[index] = raw.applied[seat]&(1<<flag) != 0
			}
		}
	}
	frame, err := a.frame(raw, applied)
	if err != nil {
		return netcode.Frame{}, err
	}
	for index, command := range input.Commands {
		if applied[index] || command.Kind != ArenaMelee || command.BufferUntil == 0 ||
			len(command.Payload) != 0 && !a.roundMatches(command.Payload) {
			continue
		}
		seat := slices.Index(a.players[:], command.Actor)
		if command.Actor == 0 || seat < 0 || raw.players[seat].health <= 0 {
			continue
		}
		ready := a.origin + raw.players[seat].readyTick
		if command.CanDefer(input.Tick, ready) {
			deferCombatCommand(&frame.CommandDeferredUntil, len(input.Commands), index, ready)
		}
	}
	tagPlayerWindups(&frame, input.Commands)
	return frame, nil
}

// The simulation reports at most one accepted melee startup per actor per tick.
// Use its accepted-command mask so duplicate or rejected inputs cannot own a cue.
func tagPlayerWindups(frame *netcode.Frame, commands []netcode.Command) {
	for i := range frame.Events {
		event := &frame.Events[i]
		if event.Kind != ArenaWindupEvent {
			continue
		}
		for j, command := range commands {
			if frame.CommandApplied[j] && command.Kind == ArenaMelee &&
				command.Actor == event.Source && command.Sequence != 0 {
				event.Origin = command.PredictionOrigin(0)
				break
			}
		}
	}
}

func (a *arena) tryRestart(input netcode.TickInput, applied []bool) (netcode.Frame, bool, error) {
	for index, command := range input.Commands {
		if command.Kind != ArenaRestart || command.Actor == 0 || !slices.Contains(a.players[:], command.Actor) ||
			!a.roundMatches(command.Payload) {
			continue
		}
		state, err := a.readFrame()
		if err != nil {
			return netcode.Frame{}, false, err
		}
		if !a.finished(state) {
			return netcode.Frame{}, false, nil
		}
		if err := a.reset(); err != nil {
			return netcode.Frame{}, false, err
		}
		a.origin = input.Tick
		a.revision++
		applied[index] = true
		fresh, err := a.readFrame()
		if err != nil {
			return netcode.Frame{}, false, err
		}
		frame, err := a.frame(fresh, applied)
		return frame, true, err
	}
	return netcode.Frame{}, false, nil
}

func (a *arena) finished(frame arenaFrame) bool {
	if frame.npc.health == 0 {
		return true
	}
	for seat, player := range a.players {
		if player != 0 && frame.players[seat].health > 0 {
			return false
		}
	}
	return true
}

func (a *arena) roundMatches(payload []byte) bool {
	return len(payload) == roundRevisionBytes && binary.LittleEndian.Uint32(payload) == a.revision
}

func (a *arena) updateSeat(change netcode.SeatChange, tick netcode.Tick) error {
	if change.Actor == 0 {
		return errors.New("invalid Arena seat actor")
	}
	seat := slices.Index(a.players[:], change.Actor)
	if change.Join {
		if seat >= 0 {
			return errors.New("Arena player already present")
		}
		seat = slices.Index(a.players[:], netcode.ActorID(0))
		if a.players == [ArenaPlayerCapacity]netcode.ActorID{} {
			a.origin = tick - 1
		}
	}
	if seat < 0 {
		return errors.New("Arena seat unavailable")
	}
	if change.Join {
		profile, admission, err := decodePlayerProfile(change.Initial)
		if err != nil {
			return fmt.Errorf("decode arena player profile: %w", err)
		}
		if admission.Passage != nil {
			return errors.New("arena admission cannot carry expedition combat state")
		}
		if a.lib.spawnArenaPlayer(a.handle, seat, &profile) < 0 {
			return errors.New("cannot spawn the C++ Arena seat")
		}
		a.profiles[seat] = profile
		a.players[seat] = change.Actor
	} else {
		if a.lib.removeArenaPlayer(a.handle, seat) < 0 {
			return errors.New("cannot remove the C++ Arena seat")
		}
		a.profiles[seat] = nativePlayerProfile{}
		a.players[seat] = 0
		if a.players == [ArenaPlayerCapacity]netcode.ActorID{} {
			a.revision++
			return a.reset()
		}
	}
	return nil
}

func (a *arena) frame(raw arenaFrame, applied []bool) (netcode.Frame, error) {
	records, err := a.appendAttributeRecords(nil)
	if err != nil {
		return netcode.Frame{}, err
	}
	actors := []netcode.ActorState{a.actor(ArenaNPC, raw.npc)}
	for seat, player := range a.players {
		if player != 0 {
			actors = append(actors, a.actor(player, raw.players[seat]))
		}
	}
	ids := [3]netcode.ActorID{a.players[0], ArenaNPC, a.players[1]}
	var events []netcode.WorldEvent
	for _, event := range raw.events[:raw.count] {
		events = append(events, netcode.WorldEvent{
			Kind: event.kind, Source: ids[event.source], Target: ids[event.target], Value: event.value,
		})
	}
	return netcode.Frame{Actors: actors, Events: events, CommandApplied: applied, Records: records}, nil
}

func (a *arena) actor(id netcode.ActorID, f fighterView) netcode.ActorState {
	return fighterState(id, f, a.revision, a.origin, a.tick, &combat.View{})
}

func fighterState(id netcode.ActorID, f fighterView, revision uint32, origin, roomTick netcode.Tick, view *combat.View) netcode.ActorState {
	impact, ready := f.impactTick, f.readyTick
	if impact != 0 {
		impact += origin
	}
	if ready != 0 {
		ready += origin
	}
	actor := netcode.ActorState{
		ID: id, X: f.x, Z: f.z, MotionRevision: revision, MoveUnitsPerTick: f.speed,
	}
	if f.attackBuffTicksLeft != 0 {
		actor.Statuses = []netcode.ActorStatus{{ID: ArenaAttackBuffStatus, ExpiresAtTick: roomTick + netcode.Tick(f.attackBuffTicksLeft)}}
	}
	view.Health, view.MaxHealth, view.HitRadius = f.health, f.maxHealth, 200
	view.AttackImpactTick, view.AttackReadyTick = uint64(impact), uint64(ready)
	view.AttackDamage, view.AttackRange, view.AttackWindupTicks = f.attackDamage, uint32(f.attackRange), f.attackWindupTicks
	return combat.WithView(actor, view)
}
