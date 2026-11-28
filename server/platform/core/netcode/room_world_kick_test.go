package netcode

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

type kickCommitFixture struct {
	World
	target ActorID
}

func (world *kickCommitFixture) Step(input TickInput, history History) (Frame, error) {
	frame, err := world.World.Step(input, history)
	if world.target != 0 {
		frame.KickActors = []ActorID{world.target}
		frame.Events = []WorldEvent{{Kind: 1, Target: world.target}}
	}
	return frame, err
}

func TestWorldKickIsInvisibleWhenEffectCommitFails(t *testing.T) {
	failed := errors.New("commit denied")
	var journal bytes.Buffer
	var fixture *kickCommitFixture
	var committed RoomEvents
	room, err := newRoom("kick", RoomOptions{Config: DefaultRoomConfig(), Record: &journal, Ruleset: "kick/v1",
		NewWorld: func(initial []byte) (World, error) {
			world, err := makeTestWorld(initial)
			fixture = &kickCommitFixture{World: world}
			return fixture, err
		},
		CommitEvents: func(_ context.Context, batch RoomEvents) error {
			committed = batch
			return failed
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	peer, welcome := joinTest(t, room, 1, "alice", nil)
	fixture.target = ActorID(welcome.ActorId)
	prior, _ := room.State()
	priorMembership := room.Membership(0)
	journalSize := journal.Len()
	err = room.advance(t.Context())
	if !errors.Is(err, failed) || len(committed.Events) != 1 || committed.Events[0].Target != fixture.target {
		t.Fatalf("did not reach existing effect commit: %+v %v", committed, err)
	}
	tick, _ := room.State()
	var token [resumeTokenBytes]byte
	copy(token[:], welcome.ResumeToken)
	if tick != prior || peer.stop.Load() || journal.Len() != journalSize || len(room.nextSeats) != 0 ||
		room.byToken[token] != room.seats[fixture.target] || room.Membership(0).Revision != priorMembership.Revision {
		t.Fatal("failed commit exposed an eviction, frame, or replay record")
	}
	room.finish(err)
}

func TestWorldKickValidationAndReplayDeparture(t *testing.T) {
	input := TickInput{Tick: 24, Players: []PlayerInput{{Actor: 1}, {Actor: 3}}}
	for _, bad := range [][]ActorID{{0}, {1, 1}, {1, 4}, {1, 3, 7}} {
		if _, err := normalizeWorldKicks(bad, input, 2); err == nil {
			t.Fatalf("accepted invalid kick targets: %v", bad)
		}
	}
	ids := []ActorID{3, 1}
	canonical, err := normalizeWorldKicks(ids, input, 2)
	if err != nil || !slices.Equal(canonical, []ActorID{1, 3}) || ids[0] != 3 {
		t.Fatalf("unexpected kick normalization: %v %v", canonical, err)
	}
	frame := Frame{KickActors: []ActorID{1}}
	cases := []TickInput{
		{Tick: 25, Players: []PlayerInput{{Actor: 3}}},
		{Tick: 25, Seats: []SeatChange{{Actor: 1}, {Actor: 1}}},
		{Tick: 25, Seats: []SeatChange{{Actor: 1}, {Actor: 1, Join: true}}},
		{Tick: 25, Seats: []SeatChange{{Actor: 1}}, Players: []PlayerInput{{Actor: 1}}},
	}
	for _, invalid := range cases {
		if err := validateRecordedWorldKicks(frame, invalid); err == nil {
			t.Fatalf("accepted incorrect replay departure: %+v", invalid)
		}
	}
	if err := validateRecordedWorldKicks(frame, TickInput{Tick: 25, Seats: []SeatChange{{Actor: 1}}}); err != nil {
		t.Fatal(err)
	}
}

func TestWorldKickFencesAndSurvivesPostCommitObservation(t *testing.T) {
	for _, fenced := range []bool{true, false} {
		name := "observer failure"
		if fenced {
			name = "authority lost"
		}
		t.Run(name, func(t *testing.T) {
			cause := errors.New("observer failed")
			var fixture *kickCommitFixture
			commits := 0
			room, err := newRoom("kick", RoomOptions{Config: DefaultRoomConfig(),
				NewWorld: func(initial []byte) (World, error) {
					world, err := makeTestWorld(initial)
					fixture = &kickCommitFixture{World: world}
					return fixture, err
				},
				Active:        func() bool { return !fenced || fixture.target == 0 },
				CommitEvents:  func(context.Context, RoomEvents) error { commits++; return nil },
				ObserveEvents: func(RoomEvents) error { return cause },
			})
			if err != nil {
				t.Fatal(err)
			}
			peer, welcome := joinTest(t, room, 1, "alice", nil)
			fixture.target = ActorID(welcome.ActorId)
			err = room.advance(t.Context())
			if fenced {
				if !errors.Is(err, errRoomAuthorityLost) || commits != 0 || peer.stop.Load() || room.tick != 1 {
					t.Fatalf("fenced kick produced an effect: %v (%d commits, tick %d)", err, commits, room.tick)
				}
			} else if !errors.Is(err, cause) || commits != 1 || room.seats[fixture.target] != nil || room.tick != 2 ||
				recvTest(t, peer).GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_KICKED {
				t.Fatalf("post-commit observer altered the final seat outcome: %v (%d commits, tick %d)", err, commits, room.tick)
			}
			room.finish(err)
		})
	}
}
