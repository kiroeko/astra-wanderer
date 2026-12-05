package netcode

import (
	"crypto/sha256"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

func TestDeviceHandoffRotatesAnUnusedTicket(t *testing.T) {
	room, err := newRoom("pending-handoff", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)
	room.requireReservations = true
	grants, err := room.reserve([]Admission{{Principal: "pilot", ActorData: []byte{42}}}, time.Minute, time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	room.accepting = false
	hash := sha256.Sum256([]byte("replacement"))
	var fresh, retry SeatReservation
	for _, result := range []*SeatReservation{&fresh, &retry} {
		advanceRecordControl(t, room, func() error {
			var err error
			*result, err = room.RebindSeatTicket(t.Context(), "pilot", hash)
			return err
		})
	}
	if fresh != retry || fresh.Ticket == grants[0].Ticket || !fresh.ExpiresAt.Equal(grants[0].ExpiresAt) || len(room.reservations) != 1 {
		t.Fatal("rebind did not rotate just the ticket while preserving its deadline and reservation")
	}
	if _, ok := room.consumeReservation(grants[0].Ticket[:], time.Now()); ok {
		t.Fatal("the replaced ticket could still enter the room")
	}
	if admission, ok := room.consumeReservation(fresh.Ticket[:], time.Now()); !ok || admission.Principal != "pilot" || admission.ActorData[0] != 42 {
		t.Fatal("the replacement did not retain the original admission")
	}
}

func TestDeviceHandoffKeepsASuspendedSeatAndItsOriginalDeadline(t *testing.T) {
	for _, live := range []bool{true, false} {
		name := "existing disconnect"
		if live {
			name = "connected last player"
		}
		t.Run(name, func(t *testing.T) {
			room, err := newRoom("device-handoff", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld, EndWhenVacant: live})
			if err != nil {
				t.Fatal(err)
			}
			defer room.finish(nil)
			old, welcome := joinRetentionSeat(t, room, 1, "pilot", ReconnectRetention{Duration: time.Second})
			var before ReconnectHold
			if !live {
				old.gone.Store(true)
				advanceTest(t, room, 1)
				before = lookupReconnectHold(t, room, "pilot")
			}
			token := sha256.Sum256([]byte("replacement"))
			hash := sha256.Sum256(token[:])
			var deadline time.Time
			advanceRecordControl(t, room, func() error {
				var err error
				deadline, err = room.RebindSeatResume(t.Context(), "pilot", hash)
				return err
			})
			if !live && !deadline.Equal(before.Deadline) {
				t.Fatalf("device switch extended the disconnected seat's deadline: %v / %v", before.Deadline, deadline)
			}
			if live && recvTest(t, old).GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_SESSION_REPLACED {
				t.Fatal("old device did not receive the exact end-of-session reason")
			}
			stale := newPeer(2, room.config.ReliableQueueSize)
			enqueue(t, room, stale, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{ResumeToken: welcome.ResumeToken}}})
			advanceTest(t, room, 1)
			if recvTest(t, stale).GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
				t.Fatal("previous resume token still controlled the same seat")
			}
			_, continued := joinTest(t, room, 3, "", token[:])
			if continued.ActorId != welcome.ActorId || continued.Baseline.Epoch != welcome.Baseline.Epoch {
				t.Fatal("the replacement credential did not continue the original actor")
			}
		})
	}
}

func TestPerSeatReconnectRetentionAndExactManagedRelease(t *testing.T) {
	events := make([]SeatLifecycleEvent, 0)
	room, err := newRoom("retention", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld,
		ObserveSeats: func(event SeatLifecycleEvent) { events = append(events, event) }})
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)

	fixed, short := joinRetentionSeat(t, room, 1, "fixed", ReconnectRetention{Duration: 250 * time.Millisecond})
	managed, long := joinRetentionSeat(t, room, 2, "managed", ReconnectRetention{Duration: time.Minute, Managed: true})
	if fixed == nil || managed == nil || short == nil || long == nil {
		t.Fatal("expected two independent seats")
	}
	fixed.gone.Store(true)
	managed.gone.Store(true)
	advanceTest(t, room, 1)
	firstFixed, firstManaged := lookupReconnectHold(t, room, "fixed"), lookupReconnectHold(t, room, "managed")
	if firstFixed.Link.Actor != ActorID(short.ActorId) || firstFixed.Managed || !firstFixed.Deadline.Before(firstManaged.Deadline) {
		t.Fatalf("fixed and managed seats did not keep independent grace: %+v, %+v", firstFixed, firstManaged)
	}
	release := func(principal string, hold ReconnectHold, want bool) {
		t.Helper()
		advanceRecordControl(t, room, func() error {
			tick, err := room.ReleaseReconnectHold(t.Context(), principal, hold)
			if (tick != 0) != want {
				t.Errorf("release %s at link %+v returned tick %d, want release %t (error %v)", principal, hold.Link, tick, want, err)
			}
			return err
		})
	}
	release("fixed", firstFixed, false)
	advanceTest(t, room, 15)
	staleFixed := newPeer(11, room.config.ReliableQueueSize)
	enqueue(t, room, staleFixed, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{ResumeToken: short.ResumeToken}}})
	advanceTest(t, room, 1)
	if failure := recvTest(t, staleFixed).GetFailure(); failure.GetCode() != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
		t.Fatalf("expired fixed hold accepted its old bearer: %v", failure)
	}
	waiting := lookupReconnectHold(t, room, "managed")
	if waiting != firstManaged || room.Occupancy().Reconnecting != 1 {
		t.Fatalf("fixed expiry changed the other hold: before %+v, after %+v, occupancy %+v", firstManaged, waiting, room.Occupancy())
	}
	resumed, welcome := joinTest(t, room, 3, "", long.ResumeToken)
	if welcome.ActorId != long.ActorId {
		t.Fatalf("managed hold joined a different actor: %v", welcome)
	}
	release("managed", firstManaged, false)
	resumed.gone.Store(true)
	advanceTest(t, room, 1)
	release("managed", firstManaged, false) // Last transport #1 can no longer affect #2.
	hold := lookupReconnectHold(t, room, "managed")
	if !hold.Managed || hold.Link != (ConnectedLink{Actor: ActorID(long.ActorId), Version: 2}) || time.Until(hold.Deadline) < 30*time.Second {
		t.Fatalf("incorrect managed hold: %+v", hold)
	}
	// An incoming resume and release drain in the same authority tick.
	staleManaged := newPeer(10, room.config.ReliableQueueSize)
	enqueue(t, room, staleManaged, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{ResumeToken: long.ResumeToken}}})
	release("managed", hold, true)
	if failure := recvTest(t, staleManaged).GetFailure(); failure.GetCode() != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
		t.Fatalf("released hold accepted its old bearer: %v", failure)
	}
	if room.Occupancy().Reconnecting != 0 {
		t.Fatal("ended holds still occupy capacity")
	}
	for _, event := range events {
		if event.Actor == hold.Link.Actor && event.Kind == SeatLeft && event.Reason == SeatResumeReleased {
			return
		}
	}
	t.Fatal("managed release did not publish its lifecycle reason")
}

func TestReconnectCheckpointPreservesAnExistingAbsoluteDeadline(t *testing.T) {
	factory := func([]byte) (World, error) {
		return &authorityTestWorld{Players: make(map[ActorID]ActorState)}, nil
	}
	opts := RoomOptions{Config: DefaultRoomConfig(), Ruleset: "retention/v1", NewWorld: factory, Recovery: &RoomRecovery{}}
	source, err := newRoom("durable-retention", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer source.finish(nil)
	_, linked := joinRetentionSeat(t, source, 1, "linked", ReconnectRetention{Duration: time.Minute})
	waiting, old := joinRetentionSeat(t, source, 2, "waiting", ReconnectRetention{Duration: 450 * time.Millisecond, Managed: true})
	waiting.gone.Store(true)
	advanceTest(t, source, 1)
	image, err := source.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	sourceHold := lookupReconnectHold(t, source, "waiting")
	deadline := sourceHold.Deadline
	opts.Recovery = &RoomRecovery{Checkpoint: image, ResumeBy: time.Now().Add(time.Minute)}
	target, err := newRoom(source.Name(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer target.finish(nil)
	if seat := target.identities["waiting"]; !seat.reconnect.Managed || seat.resumeBy.After(deadline) || deadline.Sub(seat.resumeBy) > time.Millisecond {
		t.Fatalf("restoration reset the original deadline %v: %+v", deadline, seat)
	}
	if tick, err := target.ReleaseReconnectHold(t.Context(), "waiting", sourceHold); tick != 0 || err != nil {
		t.Fatalf("an old authority handle released the restored hold: %d %v", tick, err)
	}
	time.Sleep(time.Until(deadline) + time.Millisecond)
	stale := newPeer(3, target.config.ReliableQueueSize)
	enqueue(t, target, stale, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{ResumeToken: old.ResumeToken}}})
	advanceTest(t, target, 1)
	if code := recvTest(t, stale).GetFailure().GetCode(); code != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
		t.Fatalf("expired hold survived restoration: %v", code)
	}
	_, welcome := joinTest(t, target, 4, "", linked.ResumeToken)
	if welcome.ActorId != linked.ActorId || welcome.GetBaseline().GetEpoch() != linked.GetBaseline().GetEpoch() ||
		target.Occupancy().Connected != 1 || target.Occupancy().Reconnecting != 0 {
		t.Fatalf("other seat did not recover independently: %v, occupancy %+v", welcome, target.Occupancy())
	}
}

func TestParkedReconnectDoesNotRenewHoldWhenLinkDropsAgain(t *testing.T) {
	factory := func([]byte) (World, error) {
		return &authorityTestWorld{Players: make(map[ActorID]ActorState)}, nil
	}
	opts := RoomOptions{Config: DefaultRoomConfig(), Ruleset: "retention/v1", NewWorld: factory, Recovery: &RoomRecovery{}}
	source, err := newRoom("parked-retention", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer source.finish(nil)
	_, first := joinRetentionSeat(t, source, 1, "first", ReconnectRetention{Duration: time.Minute})
	_, _ = joinRetentionSeat(t, source, 2, "second", ReconnectRetention{Duration: time.Minute})
	image, err := source.captureCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	opts.Recovery = &RoomRecovery{Checkpoint: image, ResumeBy: time.Now().Add(5 * time.Second)}
	target, err := newRoom(source.Name(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer target.finish(nil)
	initial := target.identities["first"].resumeBy
	link := newPeer(3, target.config.ReliableQueueSize)
	enqueue(t, target, link, "", &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{ResumeToken: first.ResumeToken}}})
	advanceTest(t, target, 1)
	if !target.waitingForResume || target.identities["first"].peer != link || link.queuedReliable() != 0 {
		t.Fatal("restored room should still wait for the other original link")
	}
	link.gone.Store(true)
	advanceTest(t, target, 1)
	if first := target.identities["first"]; first.peer != nil || !first.reconnectBy().Equal(initial) || !target.waitingForResume {
		t.Fatalf("a link lost before the recovered baseline renewed the room's deadline: %+v", first)
	}
}

func lookupReconnectHold(t *testing.T, room *Room, principal string) ReconnectHold {
	t.Helper()
	var hold ReconnectHold
	advanceRecordControl(t, room, func() error {
		var err error
		hold, err = room.ReconnectHold(t.Context(), principal)
		return err
	})
	return hold
}

func joinRetentionSeat(t *testing.T, room *Room, id Connection, principal string, policy ReconnectRetention) (*peer, *wire.Welcome) {
	t.Helper()
	p := newPeer(id, room.config.ReliableQueueSize)
	data := &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{Version: ProtocolVersion, Room: room.name}}}
	if !room.submit(roomInput{peer: p, packet: data, admission: Admission{Principal: principal, Reconnect: policy}}) {
		t.Fatal("room rejected inbox input")
	}
	advanceTest(t, room, 1)
	welcome := recvTest(t, p).GetWelcome()
	if welcome == nil {
		t.Fatal("room did not admit the configured seat")
	}
	return p, welcome
}
