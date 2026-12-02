package netcode

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

func TestGroupReservationIsAtomic(t *testing.T) {
	config := DefaultRoomConfig()
	config.MaxPlayers = 3
	room, err := newRoom("managed", RoomOptions{Config: config, NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	room.requireReservations = true
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	go room.run(ctx)
	t.Cleanup(func() { cancel(); <-room.done })

	type result struct {
		ids    []Admission
		grants []SeatReservation
		err    error
	}
	results := make(chan result, 2)
	for _, group := range [][]Admission{{{Principal: "a"}, {Principal: "b"}}, {{Principal: "c"}, {Principal: "d"}}} {
		go func() {
			grants, err := room.ReserveSeats(ctx, group, time.Minute)
			results <- result{group, grants, err}
		}()
	}
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || len(winner.grants) != 2 || !errors.Is(loser.err, ErrRoomFull) || room.Occupancy().Reserved != 2 {
		t.Fatalf("group reservation was not atomic: errors %v, %v, occupancy %+v", winner.err, loser.err, room.Occupancy())
	}
	reused, err := room.ReserveSeats(ctx, winner.ids, time.Minute)
	if err != nil || len(reused) != 2 || reused[0] != winner.grants[0] || reused[1] != winner.grants[1] {
		t.Fatalf("retry did not receive the existing reservations: %v", err)
	}
	if err := room.SetAccepting(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := room.ReserveSeats(ctx, loser.ids[:1], time.Minute); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("locked room accepted reservation: %v", err)
	}
	if err := room.Leave(ctx, winner.ids[0].Principal); err != nil || room.Occupancy().Reserved != 1 {
		t.Fatalf("canceling a pending seat did not release it: %v", err)
	}
}

func TestReservationDeadlinePreservesIssuedTickets(t *testing.T) {
	deadline := time.Now()
	room, err := newRoom("entry-deadline", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld,
		ReservationDeadline: deadline})
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)
	room.requireReservations = true
	entrant := []Admission{{Principal: "invited"}}
	grant, err := room.reserve(entrant, time.Minute, deadline.Add(-time.Second), true)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := room.reserve(entrant, time.Minute, deadline, true)
	if err != nil || repeated[0] != grant[0] {
		t.Fatalf("entry deadline changed a live reservation: %+v (%v)", repeated, err)
	}
	if _, err := room.reserve([]Admission{{Principal: "new"}}, time.Minute, deadline, true); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("a fresh reservation was issued after entry closed: %v", err)
	}
	peer := newPeer(1, room.config.ReliableQueueSize)
	enqueue(t, room, peer, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{Ticket: grant[0].Ticket[:]}}})
	advanceTest(t, room, 1)
	if recvTest(t, peer).GetWelcome() == nil {
		t.Fatal("an already-issued ticket could not be consumed after entry closed")
	}
}

func TestManagedJoinConsumesTicketAndLeaveRevokesResume(t *testing.T) {
	room, err := newRoom("managed", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)
	room.requireReservations = true
	grant, err := room.reserve([]Admission{{Principal: "alice", ActorData: []byte{42}}}, time.Minute, time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	join := &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{Ticket: grant[0].Ticket[:]}}}
	player := newPeer(1, room.config.ReliableQueueSize)
	enqueue(t, room, player, "", join)
	advanceTest(t, room, 1)
	welcome := recvTest(t, player).GetWelcome()
	if welcome == nil || len(welcome.GetBaseline().GetActors()) != 2 || welcome.GetBaseline().GetActors()[0].GetX() != 42 {
		t.Fatalf("managed join did not load the reserved actor: %v", welcome)
	}
	duplicate := newPeer(2, room.config.ReliableQueueSize)
	enqueue(t, room, duplicate, "", join)
	advanceTest(t, room, 1)
	if code := recvTest(t, duplicate).GetFailure().GetCode(); code != wire.FailureCode_FAILURE_CODE_UNAUTHORIZED {
		t.Fatalf("used ticket was accepted: %v", code)
	}
	resumed, baseline := joinTest(t, room, 3, "", welcome.GetResumeToken())
	if baseline.GetActorId() != welcome.GetActorId() {
		t.Fatal("resume changed actor")
	}
	room.control <- func(input *TickInput) error {
		return room.removeSeat(room.identities["alice"], input, RoomPluginLeft)
	}
	advanceTest(t, room, 1)
	if !resumed.stop.Load() || room.Occupancy().Connected != 0 {
		t.Fatal("leave did not release the connected seat")
	}
	stale := newPeer(4, room.config.ReliableQueueSize)
	enqueue(t, room, stale, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{ResumeToken: welcome.GetResumeToken()}}})
	advanceTest(t, room, 1)
	if code := recvTest(t, stale).GetFailure().GetCode(); code != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
		t.Fatalf("left seat was resumed: %v", code)
	}
	expired, err := room.reserve([]Admission{{Principal: "bob"}}, time.Second, time.Now().Add(-time.Minute), true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := room.consumeReservation(expired[0].Ticket[:], time.Now()); ok || len(room.reservations) != 0 {
		t.Fatal("expired ticket was accepted or kept its seat")
	}
}
