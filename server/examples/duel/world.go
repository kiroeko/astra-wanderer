// Package duel contains a two-player ruleset and its production host example.
package duel

import (
	"cmp"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const strikeKind = 1

type duelWorld struct {
	startingHealth byte
	health         map[netcode.ActorID]byte
}

func newDuel(initial []byte) (netcode.World, error) {
	if len(initial) != 1 || initial[0] == 0 {
		return nil, errors.New("duel requires positive starting health")
	}
	return &duelWorld{startingHealth: initial[0], health: make(map[netcode.ActorID]byte)}, nil
}

func (*duelWorld) TickRate() uint32                     { return 60 }
func (*duelWorld) Close() error                         { return nil }
func (*duelWorld) InitialFrame() (netcode.Frame, error) { return netcode.Frame{}, nil }

func (w *duelWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	for _, seat := range input.Seats {
		if seat.Join {
			w.health[seat.Actor] = w.startingHealth
		} else {
			delete(w.health, seat.Actor)
		}
	}
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands)), CommandResponses: make([][]byte, len(input.Commands))}
	for i, command := range input.Commands {
		if len(w.health) != 2 || w.health[command.Actor] == 0 || command.Kind != strikeKind {
			continue
		}
		for target, health := range w.health {
			if target == command.Actor || health == 0 {
				continue
			}
			w.health[target] = health - 1
			frame.CommandApplied[i] = true
			frame.CommandResponses[i] = []byte{health - 1}
		}
	}
	for id, health := range w.health {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: id, Data: []byte{health}})
	}
	slices.SortFunc(frame.Actors, func(a, b netcode.ActorState) int { return cmp.Compare(a.ID, b.ID) })
	return frame, nil
}

func roomOptions() netcode.RoomOptions {
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers, config.MaxActors = 2, 2
	return netcode.RoomOptions{Config: config, Initial: []byte{2}, NewWorld: newDuel,
		Actions: []netcode.ActionRegistration{{Kind: strikeKind, Name: "strike", PayloadBytes: []int{0}}}}
}
