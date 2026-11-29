package netcode

import (
	"context"
	"errors"
	"testing"
	"time"
)

type transferTestWorld struct{ *testWorld }

func (w transferTestWorld) CaptureSeatTransfer(actor ActorID) ([]byte, error) {
	return []byte{byte(w.players[actor].X)}, nil
}

func TestDepartureValidatesTheCompletedActorBeforeRetiringSeat(t *testing.T) {
	room, err := newRoom("passage-source", RoomOptions{Config: DefaultRoomConfig(), NewWorld: func([]byte) (World, error) {
		return transferTestWorld{&testWorld{players: make(map[ActorID]ActorState)}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	peer, welcome := joinTest(t, room, 1, "traveller", nil)
	actor := ActorID(welcome.ActorId)
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	go room.run(ctx)
	defer func() { stop(); <-room.done }()

	rejected := errors.New("position no longer permits departure")
	if _, err := room.DepartSeat(ctx, "traveller", actor, func(ActorState, []byte) ([]byte, error) {
		return nil, rejected
	}); !errors.Is(err, rejected) || room.Occupancy().Connected != 1 || peer.stop.Load() {
		t.Fatalf("the rejected check displaced its source seat: %v", err)
	}
	departure, err := room.DepartSeat(ctx, "traveller", actor, func(at ActorState, opaque []byte) ([]byte, error) {
		if at.ID != actor || len(opaque) != 1 || byte(at.X) != opaque[0] {
			return nil, errors.New("portable state did not match the completed actor")
		}
		return []byte{opaque[0] + 3}, nil
	})
	if err != nil || departure.FirstAbsentTick <= Tick(welcome.Baseline.Tick) || len(departure.ActorData) != 1 ||
		departure.ActorData[0] != 23 || room.Occupancy().Connected != 0 || !peer.stop.Load() {
		t.Fatalf("departure did not capture and retire its exact actor: %+v %v", departure, err)
	}
}
