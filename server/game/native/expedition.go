//go:build amd64 && (windows || (linux && cgo))

package native

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	ExpeditionPlayerCapacity = 8
	ExpeditionRuleset        = "expedition/v1"
)

type expeditionCommand struct {
	playerCommand
	target                               uint32
	playerViewX, playerViewZ, npcX, npcZ int32
}

type expeditionFrame struct {
	players                   [ExpeditionPlayerCapacity]fighterView
	applied                   [ExpeditionPlayerCapacity]uint32
	npcCount, npcSteps, count uint32
	events                    [64]arenaEvent
}

type expeditionNPC struct {
	code    uint32
	_       uint32
	fighter fighterView
}

type expedition struct {
	lib                       *Library
	rate                      uint32
	tick                      netcode.Tick
	layout                    *exploration.Layout
	catalog                   *exploration.CollisionCatalog
	handle                    uintptr
	players                   [ExpeditionPlayerCapacity]netcode.ActorID
	profiles                  [ExpeditionPlayerCapacity]nativePlayerProfile
	revisions                 [ExpeditionPlayerCapacity]uint32
	last                      expeditionFrame
	npcs                      []expeditionNPC
	hits                      map[netcode.ActorID]map[netcode.ActorID]struct{}
	completedGuards           map[uint32]bool
	worldEncounterStateLoaded bool
	residency                 expeditionResidency
	projectiles               expeditionProjectiles
	worldObjects              expeditionWorldObjects
}

func (lib *Library) NewExpedition(initial []byte) (netcode.World, error) {
	var layout exploration.Layout
	if err := json.Unmarshal(initial, &layout); err != nil {
		return nil, fmt.Errorf("read expedition layout: %w", err)
	}
	return lib.NewExpeditionLayout(&layout)
}

// NewExpeditionLayout binds the live host's shared immutable authored data.
func (lib *Library) NewExpeditionLayout(layout *exploration.Layout) (netcode.World, error) {
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		return nil, err
	}
	e := &expedition{lib: lib, layout: layout, catalog: catalog}
	if err := e.SetTickRate(netcode.DefaultRoomConfig().TicksPerSecond); err != nil {
		return nil, err
	}
	if err := e.ConfigureRoom(netcode.DefaultRoomConfig()); err != nil {
		return nil, errors.Join(err, e.Close())
	}
	return e, nil
}

func (e *expedition) ConfigureRoom(config netcode.RoomConfig) error {
	e.npcs = make([]expeditionNPC, config.MaxActors-config.MaxPlayers)
	return nil
}

func (e *expedition) RecordGrid() netcode.RecordGrid { return e.layout.InterestGrid() }

func (e *expedition) ChunkExists(cell netcode.ChunkID) bool {
	return e.catalog.ChunkExists(cell)
}

func (e *expedition) visibleAt(viewer, other netcode.ActorState) bool {
	return e.RecordGrid().InView(viewer, other.Space, other.X, other.Z)
}

func (e *expedition) SetTickRate(rate uint32) error {
	handle := e.lib.createExpedition(e.layout, rate)
	if handle == 0 {
		return errors.New("cannot load the C++ expedition map")
	}
	e.Close()
	e.handle, e.rate = handle, rate
	e.last = expeditionFrame{}
	e.residency = expeditionResidency{}
	e.worldObjects = expeditionWorldObjects{}
	e.hits = make(map[netcode.ActorID]map[netcode.ActorID]struct{})
	return nil
}

func (e *expedition) TickRate() uint32 { return e.rate }

func (e *expedition) Close() error {
	if e.handle != 0 {
		e.lib.destroyWorld(e.handle)
		e.handle = 0
	}
	return nil
}

func (e *expedition) InitialFrame() (netcode.Frame, error) {
	if e.lib.readExpedition(e.handle, &e.last, e.npcs) != 0 {
		return netcode.Frame{}, errors.New("cannot read the initial expedition state")
	}
	frame := e.frame(nil)
	return frame, nil
}

func (e *expedition) changeSeat(change netcode.SeatChange) error {
	seat := slices.Index(e.players[:], change.Actor)
	if change.Join {
		if change.Actor == 0 || seat >= 0 {
			return errors.New("invalid expedition player admission")
		}
		seat = slices.Index(e.players[:], 0)
	}
	if seat < 0 {
		return errors.New("expedition seat unavailable")
	}
	if !change.Join {
		if e.lib.setExpeditionPlayer(e.handle, seat, nil) != 0 {
			return errors.New("cannot remove the expedition actor")
		}
		e.players[seat] = 0
		e.profiles[seat] = nativePlayerProfile{}
		for _, hits := range e.hits {
			delete(hits, change.Actor)
		}
		return nil
	}
	profile, err := decodePlayerProfile(change.Initial)
	if err != nil {
		return err
	}
	if err := e.spawn(seat, profile); err != nil {
		return err
	}
	e.players[seat], e.profiles[seat] = change.Actor, profile
	e.last.players[seat] = fighterView{}
	return nil
}

func (e *expedition) spawn(seat int, profile nativePlayerProfile) error {
	point := e.spawnPoint(seat, profile)
	profile.x, profile.z = point.X, point.Z
	profile.fields |= nativeProfilePosition
	if e.lib.setExpeditionPlayer(e.handle, seat, &profile) != 0 {
		return errors.New("cannot spawn the expedition actor")
	}
	e.revisions[seat]++
	return nil
}

func (e *expedition) Step(input netcode.TickInput, history netcode.History) (netcode.Frame, error) {
	e.tick = input.Tick
	if input.WorldState != nil && !e.worldEncounterStateLoaded {
		completed, err := e.layout.CompletedEncounterGuards(input.WorldState.Data)
		if err != nil {
			return netcode.Frame{}, fmt.Errorf("read completed encounters: %w", err)
		}
		e.completedGuards = completed
		e.worldEncounterStateLoaded = true
	}
	regional, err := e.residency.update(e, input)
	if err != nil {
		return netcode.Frame{}, err
	}
	for _, change := range input.Seats {
		if err := e.changeSeat(change); err != nil {
			return netcode.Frame{}, err
		}
	}
	var commands [ExpeditionPlayerCapacity]expeditionCommand
	for _, player := range input.Players {
		seat := slices.Index(e.players[:], player.Actor)
		if seat < 0 || player.Actor == 0 {
			return netcode.Frame{}, errors.New("unknown expedition player input")
		}
		commands[seat].x, commands[seat].z = player.Move.X, player.Move.Z
	}
	applied := make([]bool, len(input.Commands))
	var first [ExpeditionPlayerCapacity][2]int
	for index, command := range input.Commands {
		seat := slices.Index(e.players[:], command.Actor)
		if command.Actor == 0 || seat < 0 || len(command.Payload) < roundRevisionBytes ||
			binary.LittleEndian.Uint32(command.Payload) != e.revisions[seat] {
			continue
		}
		switch command.Kind {
		case ArenaMelee:
			attack := &commands[seat]
			if attack.actions&ArenaMelee == 0 && len(command.Payload) == expeditionMeleeBytes && e.aim(history, command, seat, attack) {
				attack.actions |= ArenaMelee
				first[seat][0] = index + 1
			}
		case ArenaAttackBuff:
			if len(command.Payload) == roundRevisionBytes && commands[seat].actions&ArenaAttackBuff == 0 {
				commands[seat].actions |= ArenaAttackBuff
				first[seat][1] = index + 1
			}
		case ArenaRestart:
			previous := e.last.players[seat]
			if len(command.Payload) != roundRevisionBytes || previous.maxHealth == 0 || previous.health > 0 {
				continue
			}
			if err := e.respawn(seat); err != nil {
				return netcode.Frame{}, err
			}
			commands[seat] = expeditionCommand{}
			first[seat] = [2]int{}
			applied[index] = true
		}
	}
	if e.lib.stepExpedition(e.handle, &commands, &e.last, e.npcs) != 0 {
		return netcode.Frame{}, fmt.Errorf("C++ expedition step failed at tick %d", input.Tick)
	}
	for seat, indices := range first {
		for flag, index := range indices {
			if index > 0 {
				applied[index-1] = e.last.applied[seat]&(1<<flag) != 0
			}
		}
	}
	projectileRecords, projectileEvents, damaged, err := e.projectiles.step(e, input, applied)
	if err != nil {
		return netcode.Frame{}, err
	}
	if damaged && e.lib.readExpedition(e.handle, &e.last, e.npcs) != 0 {
		return netcode.Frame{}, fmt.Errorf("cannot read expedition damage at tick %d", input.Tick)
	}
	frame := e.frame(applied)
	frame.RegionChanges = append(regional, projectileRecords...)
	frame.Events = append(frame.Events, projectileEvents...)
	tagPlayerWindups(&frame, input.Commands)
	return frame, nil
}

func (e *expedition) respawn(seat int) error {
	if e.lib.setExpeditionPlayer(e.handle, seat, nil) != 0 {
		return errors.New("cannot clear the defeated expedition actor")
	}
	profile := e.profiles[seat]
	profile.fields &^= nativeProfilePosition
	e.last.players[seat] = fighterView{}
	return e.spawn(seat, profile)
}

func (e *expedition) aim(history netcode.History, command netcode.Command, seat int, aim *expeditionCommand) bool {
	target := netcode.ActorID(binary.LittleEndian.Uint32(command.Payload[roundRevisionBytes:]))
	if history == nil || target < ArenaNPC || int(target-ArenaNPC) >= len(e.layout.Guards) {
		return false
	}
	player, playerFound := command.ViewedActor(history, command.Actor, nil)
	npc, npcFound := command.ViewedActor(history, target, e.visibleAt)
	if !playerFound || !npcFound || player.MotionRevision != e.revisions[seat] ||
		combat.ReadView(player).GetHealth() <= 0 || combat.ReadView(npc).GetHealth() <= 0 {
		return false
	}
	code := uint32(target - ArenaNPC)
	if code == 0 {
		aim.target = 1
	} else {
		aim.target = uint32(ExpeditionPlayerCapacity) + code
	}
	aim.playerViewX, aim.playerViewZ, aim.npcX, aim.npcZ = player.X, player.Z, npc.X, npc.Z
	return true
}

func (e *expedition) actorID(code uint32) netcode.ActorID {
	switch {
	case code == 0:
		return e.players[0]
	case code == 1:
		return ArenaNPC
	case code <= ExpeditionPlayerCapacity:
		return e.players[code-1]
	default:
		return ArenaNPC + netcode.ActorID(code-ExpeditionPlayerCapacity)
	}
}

func (e *expedition) frame(applied []bool) netcode.Frame {
	frame := netcode.Frame{Actors: make([]netcode.ActorState, 0, ExpeditionPlayerCapacity+int(e.last.npcCount)), CommandApplied: applied}
	for seat, id := range e.players {
		if id != 0 {
			frame.Actors = append(frame.Actors, fighterState(id, e.last.players[seat], e.revisions[seat], 0, e.tick))
		}
	}
	for _, npc := range e.npcs[:e.last.npcCount] {
		frame.Actors = append(frame.Actors, fighterState(e.actorID(npc.code), npc.fighter, 0, 0, e.tick))
	}
	for _, event := range e.last.events[:e.last.count] {
		world := netcode.WorldEvent{
			Kind: event.kind, Source: e.actorID(event.source), Target: e.actorID(event.target), Value: event.value,
		}
		if e.layout.Drop != nil && world.Source != 0 && world.Source < ArenaNPC && world.Target >= ArenaNPC {
			e.trackDefeat(&world)
		}
		frame.Events = append(frame.Events, world)
	}
	return frame
}

func (e *expedition) trackDefeat(event *netcode.WorldEvent) {
	switch event.Kind {
	case 2: // A positive native hit contributes to this guard's eventual defeat.
		if event.Value > 0 {
			if e.hits[event.Target] == nil {
				e.hits[event.Target] = make(map[netcode.ActorID]struct{})
			}
			e.hits[event.Target][event.Source] = struct{}{}
		}
	case ArenaDefeatedEvent:
		for _, npc := range e.npcs[:e.last.npcCount] {
			if e.actorID(npc.code) == event.Target {
				participants := slices.Sorted(maps.Keys(e.hits[event.Target]))
				*event = exploration.GuardDefeatEvent(*event, exploration.Point{X: npc.fighter.x, Z: npc.fighter.z}, participants)
				break
			}
		}
		delete(e.hits, event.Target)
	}
}
