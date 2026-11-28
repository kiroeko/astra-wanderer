package netcode

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func TestRoomAdmissionPreservesTicketsAndManualLock(t *testing.T) {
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

	reserve := func(ids ...string) ([]SeatReservation, error) {
		t.Helper()
		group := make([]Admission, len(ids))
		for i, id := range ids {
			group[i] = Admission{Principal: id}
		}
		return room.ReserveSeats(ctx, group, 0)
	}
	join := func(id Connection, payload *wire.Join) *wire.Welcome {
		t.Helper()
		client := newPeer(id, config.ReliableQueueSize)
		enqueue(t, room, client, "", &wire.Packet{Body: &wire.Packet_Join{Join: payload}})
		select {
		case data := <-client.reliable:
			var packet wire.Packet
			if err := proto.Unmarshal(data, &packet); err != nil || packet.GetWelcome() == nil {
				t.Fatalf("join did not reach current room: %v %v", &packet, err)
			}
			return packet.GetWelcome()
		case <-ctx.Done():
			t.Fatal("no join response")
			return nil
		}
	}
	initial, err := reserve("alice", "bob")
	if err != nil {
		t.Fatal(err)
	}
	shrunk, open, ttl := 1, true, 5*time.Second
	if err := room.UpdateAdmission(ctx, AdmissionUpdate{Capacity: &shrunk, ReservationTTL: &ttl}); err != nil {
		t.Fatal(err)
	}
	if _, err := reserve("charlie"); !errors.Is(err, ErrRoomFull) {
		t.Fatalf("shrunken room reserved another seat: %v", err)
	}
	retried, err := reserve("alice", "bob")
	if err != nil || len(retried) != 2 || retried[0] != initial[0] || retried[1] != initial[1] {
		t.Fatalf("shrinking or changing TTL replaced an existing ticket: %v %v", retried, err)
	}

	if err := room.SetAccepting(ctx, false); err != nil {
		t.Fatal(err)
	}
	alice := join(1, &wire.Join{Ticket: initial[0].Ticket[:]})
	join(2, &wire.Join{Ticket: initial[1].Ticket[:]})
	resumed := join(3, &wire.Join{ResumeToken: alice.GetResumeToken()})
	if resumed.GetActorId() != alice.GetActorId() {
		t.Fatalf("locked and shrunken room changed the resumed actor: %v", resumed)
	}
	grown := config.MaxPlayers
	if err := room.UpdateAdmission(ctx, AdmissionUpdate{Capacity: &grown}); err != nil {
		t.Fatal(err)
	}
	if _, err := reserve("charlie"); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("growing the room removed its manual lock: %v", err)
	}
	if err := room.UpdateAdmission(ctx, AdmissionUpdate{Accepting: &open}); err != nil {
		t.Fatal(err)
	}
	if _, err := reserve("charlie", "dana"); !errors.Is(err, ErrRoomFull) || room.Occupancy().Reserved != 0 {
		t.Fatalf("room partially granted an oversized group: %v %+v", err, room.Occupancy())
	}
	before := time.Now()
	afterEdit, err := reserve("charlie")
	if err != nil {
		t.Fatal(err)
	}
	end := time.Now()
	expiry := afterEdit[0].ExpiresAt
	if expiry.Before(before.Add(ttl)) || expiry.After(end.Add(ttl)) {
		t.Fatalf("the new ticket did not get the updated TTL: %v", expiry.Sub(before))
	}
	overLimit := grown + 1
	if err := room.UpdateAdmission(ctx, AdmissionUpdate{Capacity: &overLimit}); !errors.Is(err, ErrInvalidAdmission) {
		t.Fatalf("room exceeded its hard world capacity: %v", err)
	}
}
