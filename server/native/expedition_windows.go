//go:build windows && amd64

package native

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

const (
	ExpeditionPlayerCapacity = 8
	expeditionNPCs           = 12
	expeditionViewRadius     = 8_000
)

// Used only by expeditions recorded with the original circular visibility rule.
func legacyExpeditionVisible(receiver, other netcode.ActorState) bool {
	dx, dz := int64(receiver.X)-int64(other.X), int64(receiver.Z)-int64(other.Z)
	const radius = expeditionViewRadius
	return receiver.Space == other.Space && dx >= -radius && dx <= radius &&
		dz >= -radius && dz <= radius && dx*dx+dz*dz <= radius*radius
}

type expeditionCommand struct {
	playerCommand
	target                               uint32
	playerViewX, playerViewZ, npcX, npcZ int32
}

type expeditionFrame struct {
	players [ExpeditionPlayerCapacity]fighterView
	npcs    [expeditionNPCs]fighterView
	applied [ExpeditionPlayerCapacity]uint32
	count   uint32
	events  [64]arenaEvent
}

type expedition struct {
	lib       *Library
	replayV1  bool
	rate      uint32
	tick      netcode.Tick
	layout    *exploration.Layout
	handle    uintptr
	players   [ExpeditionPlayerCapacity]netcode.ActorID
	profiles  [ExpeditionPlayerCapacity]nativePlayerProfile
	revisions [ExpeditionPlayerCapacity]uint32
	last      expeditionFrame
	drops     bool
	hits      [expeditionNPCs]map[netcode.ActorID]struct{}
}

func (lib *Library) NewExpedition(initial []byte) (netcode.World, error) {
	return lib.newExpedition(initial, false)
}

func (lib *Library) newExpedition(initial []byte, replayV1 bool) (netcode.World, error) {
	e := &expedition{lib: lib, replayV1: replayV1}
	if len(initial) > 0 {
		var layout exploration.Layout
		if err := json.Unmarshal(initial, &layout); err != nil {
			return nil, err
		}
		if err := layout.Validate(); err != nil {
			return nil, err
		}
		e.layout, e.drops = &layout, layout.Drop != nil
	}
	if err := e.SetTickRate(netcode.DefaultRoomConfig().TicksPerSecond); err != nil {
		return nil, err
	}
	// A live map catalog supplies a grid. Older journals reproduce their
	// original initial frames without regional records.
	if e.layout != nil && e.layout.RecordGrid != nil {
		return &regionalExpedition{e}, nil
	}
	return e, nil
}

type regionalExpedition struct{ *expedition }

func (e *regionalExpedition) RecordGrid() netcode.RecordGrid { return *e.layout.RecordGrid }

func (e *regionalExpedition) ChunkExists(cell netcode.ChunkID) bool {
	if cell.Space != 0 {
		return false
	}
	grid, bounds := e.RecordGrid(), e.layout.Bounds
	first := grid.ChunkAt(0, bounds.Min.X, bounds.Min.Z)
	last := grid.ChunkAt(0, bounds.Max.X, bounds.Max.Z)
	return cell.X >= first.X && cell.X <= last.X && cell.Z >= first.Z && cell.Z <= last.Z
}

func (e *expedition) visibleAt(viewer, other netcode.ActorState) bool {
	if e.layout != nil && e.layout.RecordGrid != nil && e.layout.RecordGrid.SpatialActors {
		return e.layout.RecordGrid.InView(viewer, other.Space, other.X, other.Z)
	}
	return legacyExpeditionVisible(viewer, other)
}

func (e *regionalExpedition) InitialFrame() (netcode.Frame, error) {
	frame, err := e.expedition.InitialFrame()
	if err == nil {
		frame.RegionChanges, err = e.layout.PortalRecords()
	}
	return frame, err
}

func (e *expedition) SetTickRate(rate uint32) error {
	var handle uintptr
	layout := e.layout
	if layout == nil {
		handle, _, _ = e.lib.expeditionCreate.Call(uintptr(rate))
	} else {
		handle, _, _ = e.lib.expeditionCreateMap.Call(
			uintptr(unsafe.Pointer(&layout.Bounds)), uintptr(unsafe.Pointer(&layout.Camp)), uintptr(layout.DetectionRange),
			uintptr(unsafe.Pointer(unsafe.SliceData(layout.Blockers))), uintptr(len(layout.Blockers)),
			uintptr(unsafe.Pointer(unsafe.SliceData(layout.Guards))), uintptr(len(layout.Guards)), uintptr(rate),
		)
		runtime.KeepAlive(layout)
	}
	if handle == 0 {
		return errors.New("cannot load the C++ expedition map")
	}
	e.Close()
	e.handle, e.rate = handle, rate
	return nil
}

func (e *expedition) TickRate() uint32 { return e.rate }

func (e *expedition) Close() error {
	if e.handle != 0 {
		e.lib.arenaDestroy.Call(e.handle)
		e.handle = 0
	}
	return nil
}

func (e *expedition) InitialFrame() (netcode.Frame, error) {
	status, _, _ := e.lib.expeditionState.Call(e.handle, uintptr(unsafe.Pointer(&e.last)))
	if int32(status) != 0 {
		return netcode.Frame{}, errors.New("cannot read the initial expedition state")
	}
	return e.frame(nil), nil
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
		if status, _, _ := e.lib.expeditionSetPlayer.Call(e.handle, uintptr(seat), 0); int32(status) != 0 {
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
	status, _, _ := e.lib.expeditionSetPlayer.Call(e.handle, uintptr(seat), uintptr(unsafe.Pointer(&profile)))
	if int32(status) != 0 {
		return errors.New("cannot spawn the expedition actor")
	}
	e.revisions[seat]++
	return nil
}

func (e *expedition) Step(input netcode.TickInput, history netcode.History) (netcode.Frame, error) {
	e.tick = input.Tick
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
		if command.Actor == 0 || seat < 0 || len(command.Payload) < 4 ||
			binary.LittleEndian.Uint32(command.Payload) != e.revisions[seat] {
			continue
		}
		switch command.Kind {
		case ArenaMelee:
			attack := &commands[seat]
			if attack.actions&ArenaMelee == 0 && len(command.Payload) == 8 && e.aim(history, command, seat, attack) {
				attack.actions |= ArenaMelee
				first[seat][0] = index + 1
			}
		case ArenaAttackBuff:
			if len(command.Payload) == 4 && commands[seat].actions&ArenaAttackBuff == 0 {
				commands[seat].actions |= ArenaAttackBuff
				first[seat][1] = index + 1
			}
		case ArenaRestart:
			previous := e.last.players[seat]
			if len(command.Payload) != 4 || previous.maxHealth == 0 || previous.health > 0 {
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
	status, _, _ := e.lib.expeditionStep.Call(e.handle, uintptr(unsafe.Pointer(&commands[0])), uintptr(unsafe.Pointer(&e.last)))
	if int32(status) != 0 {
		return netcode.Frame{}, fmt.Errorf("C++ expedition step failed at tick %d", input.Tick)
	}
	for seat, indices := range first {
		for flag, index := range indices {
			if index > 0 {
				applied[index-1] = e.last.applied[seat]&(1<<flag) != 0
			}
		}
	}
	return e.frame(applied), nil
}

func (e *expedition) respawn(seat int) error {
	status, _, _ := e.lib.expeditionSetPlayer.Call(e.handle, uintptr(seat), 0)
	if int32(status) != 0 {
		return errors.New("cannot clear the defeated expedition actor")
	}
	profile := e.profiles[seat]
	profile.fields &^= nativeProfilePosition
	e.last.players[seat] = fighterView{}
	return e.spawn(seat, profile)
}

func (e *expedition) aim(history netcode.History, command netcode.Command, seat int, aim *expeditionCommand) bool {
	target := netcode.ActorID(binary.LittleEndian.Uint32(command.Payload[4:]))
	if history == nil || target < ArenaNPC || target >= ArenaNPC+expeditionNPCs {
		return false
	}
	player, playerFound := command.ViewedActor(history, command.Actor, nil)
	npc, npcFound := command.ViewedActor(history, target, e.visibleAt)
	if !playerFound || !npcFound || player.MotionRevision != e.revisions[seat] ||
		player.Health <= 0 || npc.Health <= 0 {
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
	frame := netcode.Frame{Actors: make([]netcode.ActorState, 0, ExpeditionPlayerCapacity+expeditionNPCs), CommandApplied: applied}
	for seat, id := range e.players {
		if id != 0 {
			frame.Actors = append(frame.Actors, fighterState(id, e.last.players[seat], e.revisions[seat], 0, e.tick))
		}
	}
	for slot, fighter := range e.last.npcs {
		if fighter.maxHealth != 0 {
			frame.Actors = append(frame.Actors, fighterState(ArenaNPC+netcode.ActorID(slot), fighter, 0, 0, e.tick))
		}
	}
	for _, event := range e.last.events[:e.last.count] {
		world := netcode.WorldEvent{
			Kind: event.kind, Source: e.actorID(event.source), Target: e.actorID(event.target), Value: event.value,
		}
		if e.drops && world.Source != 0 && world.Source < ArenaNPC && world.Target >= ArenaNPC {
			e.trackDefeat(&world)
		}
		frame.Events = append(frame.Events, world)
	}
	if e.replayV1 {
		projectCombatReplayV1(&frame)
	}
	return frame
}

func (e *expedition) trackDefeat(event *netcode.WorldEvent) {
	slot := event.Target - ArenaNPC
	switch event.Kind {
	case 2: // A positive native hit contributes to this guard's eventual defeat.
		if event.Value > 0 {
			if e.hits[slot] == nil {
				e.hits[slot] = make(map[netcode.ActorID]struct{})
			}
			e.hits[slot][event.Source] = struct{}{}
		}
	case ArenaDefeatedEvent:
		guard := e.last.npcs[slot]
		participants := slices.Sorted(maps.Keys(e.hits[slot]))
		*event = exploration.GuardDefeatEvent(*event, exploration.Point{X: guard.x, Z: guard.z}, participants)
		e.hits[slot] = nil
	}
}
