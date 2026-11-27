//go:build windows && amd64

package native

import (
	"errors"
	"fmt"
	"unsafe"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

const (
	ArenaMelee      = 1
	ArenaAttackBuff = 2
	ArenaNPC        = netcode.ActorID(1 << 31)
)

type fighterView struct {
	x, z, speed, health, maxHealth int32
	reserved                       uint32
	impactTick, readyTick          netcode.Tick
}

type arenaEvent struct {
	kind, source, target uint32
	value                int32
}

type arenaFrame struct {
	player, npc fighterView
	count       uint32
	events      [8]arenaEvent
}

type arena struct {
	lib      *Library
	handle   uintptr
	player   netcode.ActorID
	origin   netcode.Tick
	revision uint32
}

// NewArena constructs the current one-player C++ combat prototype.
func (lib *Library) NewArena(initial []byte) (netcode.World, error) {
	if len(initial) != 0 {
		return nil, errors.New("the Arena prototype uses the built-in initial data")
	}
	world := &arena{lib: lib}
	if err := world.reset(); err != nil {
		return nil, err
	}
	return world, nil
}

func (a *arena) reset() error {
	a.Close()
	a.handle, _, _ = a.lib.arenaCreate.Call()
	if a.handle == 0 {
		return errors.New("cannot create C++ arena")
	}
	return nil
}

func (a *arena) TickRate() uint32 {
	rate, _, _ := a.lib.tickRate.Call()
	return uint32(rate)
}

func (a *arena) Close() error {
	if a.handle != 0 {
		a.lib.arenaDestroy.Call(a.handle)
		a.handle = 0
	}
	return nil
}

func (a *arena) InitialFrame() (netcode.Frame, error) {
	var raw arenaFrame
	status, _, _ := a.lib.arenaState.Call(a.handle, uintptr(unsafe.Pointer(&raw)))
	if int32(status) < 0 {
		return netcode.Frame{}, errors.New("cannot read C++ arena")
	}
	return a.frame(raw, nil), nil
}

func (a *arena) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	for _, change := range input.Seats {
		if change.Join {
			if a.player != 0 {
				return netcode.Frame{}, errors.New("Arena capacity is one player")
			}
			a.player, a.origin = change.Actor, input.Tick-1
		} else if change.Actor == a.player {
			a.player = 0
			a.revision++
			if err := a.reset(); err != nil {
				return netcode.Frame{}, err
			}
		}
	}
	if a.player == 0 {
		return a.InitialFrame()
	}
	if len(input.Players) != 1 || input.Players[0].Actor != a.player {
		return netcode.Frame{}, errors.New("invalid Arena player input")
	}
	var bits uint32
	first := [2]int{-1, -1}
	for index, command := range input.Commands {
		if command.Actor != a.player || len(command.Payload) != 0 ||
			command.Kind != ArenaMelee && command.Kind != ArenaAttackBuff {
			continue
		}
		if bits&command.Kind == 0 {
			bits |= command.Kind
			first[command.Kind-1] = index
		}
	}
	move := input.Players[0].Move
	var raw arenaFrame
	status, _, _ := a.lib.arenaStep.Call(a.handle, uintptr(move.X), uintptr(move.Z), uintptr(bits),
		uintptr(unsafe.Pointer(&raw)))
	if int32(status) < 0 {
		return netcode.Frame{}, fmt.Errorf("C++ arena step failed at tick %d", input.Tick)
	}
	applied := make([]bool, len(input.Commands))
	for flag, index := range first {
		if index != -1 {
			applied[index] = uint32(status)&(1<<flag) != 0
		}
	}
	return a.frame(raw, applied), nil
}

func (a *arena) frame(raw arenaFrame, applied []bool) netcode.Frame {
	actors := []netcode.ActorState{a.actor(ArenaNPC, raw.npc)}
	if a.player != 0 {
		actors = append(actors, a.actor(a.player, raw.player))
	}
	ids := [2]netcode.ActorID{a.player, ArenaNPC}
	var events []netcode.WorldEvent
	for _, event := range raw.events[:raw.count] {
		events = append(events, netcode.WorldEvent{
			Kind: event.kind, Source: ids[event.source], Target: ids[event.target], Value: event.value,
		})
	}
	return netcode.Frame{Actors: actors, Events: events, CommandApplied: applied}
}

func (a *arena) actor(id netcode.ActorID, f fighterView) netcode.ActorState {
	impact, ready := f.impactTick, f.readyTick
	if impact != 0 {
		impact += a.origin
	}
	if ready != 0 {
		ready += a.origin
	}
	return netcode.ActorState{
		ID: id, X: f.x, Z: f.z, MotionRevision: a.revision, MoveUnitsPerTick: f.speed,
		Health: f.health, MaxHealth: f.maxHealth, HitRadius: 200, AttackImpactTick: impact, AttackReadyTick: ready,
	}
}
