package netcode

import (
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

func TestRoomValidatesRenderViewAgainstSeatAndHistory(t *testing.T) {
	room, err := newRoom("test", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)
	peer, welcome := joinTest(t, room, 1, "player", nil)
	advanceTest(t, room, 3)
	s := room.byPeer[peer]
	for _, tc := range []struct {
		name  string
		stamp *wire.RenderView
		want  Tick
		valid bool
	}{
		{"interpolation", &wire.RenderView{FromTick: 1, ToTick: 3, Fraction: 32768}, 1, true},
		{"held", &wire.RenderView{FromTick: 3, ToTick: 3}, 3, true},
		{"extrapolated", &wire.RenderView{FromTick: 1, ToTick: 3, ExtrapolationFraction: 32768}, 3, true},
		{"beyond horizon", &wire.RenderView{FromTick: 1, ToTick: 3, ExtrapolationFraction: 2*65536 + 1}, 4, false},
		{"mixed modes", &wire.RenderView{FromTick: 1, ToTick: 3, Fraction: 1, ExtrapolationFraction: 1}, 4, false},
		{"before welcome", &wire.RenderView{FromTick: 0, ToTick: 0}, 4, false},
		{"future", &wire.RenderView{FromTick: 3, ToTick: 6, Fraction: 32768}, 4, false},
		{"off schedule", &wire.RenderView{FromTick: 2, ToTick: 3, Fraction: 32768}, 4, false},
		{"inverted", &wire.RenderView{FromTick: 3, ToTick: 1, Fraction: 32768}, 4, false},
		{"invalid fraction", &wire.RenderView{FromTick: 1, ToTick: 3, Fraction: 65536}, 4, false},
		{"missing sample uses current authority", nil, 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tick, stamp := room.resolveActionView(s, &wire.Action{View: tc.stamp})
			if tick != tc.want || (stamp != nil) != tc.valid {
				t.Fatalf("resolved tick %d, sample %+v, wanted tick %d", tick, stamp, tc.want)
			}
		})
	}
	_, capped := room.resolveActionView(s, &wire.Action{View: &wire.RenderView{
		FromTick: 1, ToTick: 3, ExtrapolationFraction: 2 * renderFractionScale}})
	if capped == nil || capped.ExtrapolationFraction != renderFractionScale {
		t.Fatalf("extrapolation passed the server clock: %+v", capped)
	}
	advanceTest(t, room, int(room.config.RewindTicks))
	stamp := &wire.Action{View: &wire.RenderView{FromTick: 1, ToTick: 3, Fraction: 32768}}
	if tick, view := room.resolveActionView(s, stamp); tick != room.tick || view != nil {
		t.Fatalf("expired stamp selected %d, %+v", tick, view)
	}
	resumed, _ := joinTest(t, room, 2, "", welcome.ResumeToken)
	s = room.byPeer[resumed]
	stamp.View = &wire.RenderView{FromTick: uint64(room.tick - 1), ToTick: uint64(room.tick - 1)}
	if tick, view := room.resolveActionView(s, stamp); tick != room.tick || view != nil {
		t.Fatalf("stamp from previous connection selected %d, %+v", tick, view)
	}
}

func TestViewedActorMatchesInterpolationAndVisibility(t *testing.T) {
	const viewer, object = 1, 2
	initial := Frame{Actors: []ActorState{{ID: viewer}, {ID: object, X: -21, Space: 7, Data: []byte{9}}}}
	history := newHistory(6, initial)
	next := Frame{Actors: []ActorState{{ID: viewer}, {ID: object, X: 0, Space: 7, Data: []byte{3}}}}
	history.append(1, next)
	command := Command{Actor: viewer, View: &RenderView{FromTick: 0, ToTick: 1, Fraction: 32768}}
	pose, found := command.ViewedActor(history, object, nil)
	if !found || pose.X != -11 || pose.Data[0] != 9 {
		t.Fatalf("unexpected interpolated object pose %+v, %v", pose, found)
	}
	visibleAtStart := func(_, other ActorState) bool { return other.Data[0] == 9 }
	pose, found = command.ViewedActor(history, object, visibleAtStart)
	if !found || pose.X != -21 {
		t.Fatalf("interpolated across the visibility boundary: %+v, %v", pose, found)
	}
	visibleAtEnd := func(_, other ActorState) bool { return other.Data[0] == 3 }
	if _, found := command.ViewedActor(history, object, visibleAtEnd); found {
		t.Fatal("an actor was visible before entering view")
	}
	history.append(2, Frame{Actors: []ActorState{{ID: viewer}, {ID: object, X: 2000, Space: 7, MotionRevision: 1}}})
	command.View = &RenderView{FromTick: 1, ToTick: 2, Fraction: 32768}
	pose, found = command.ViewedActor(history, object, nil)
	if !found || pose.X != 0 {
		t.Fatalf("interpolated across a teleport: %+v, %v", pose, found)
	}
}

func TestHistoricalRecordIsBoundedAndReadOnly(t *testing.T) {
	door := func(open byte) []RoomRecord {
		return []RoomRecord{{Collection: "doors", ID: "north", Data: []byte{open}}}
	}
	buffer := newHistory(1, Frame{Records: door(0)})
	var history RecordHistory = buffer
	buffer.append(1, Frame{Records: door(1)})
	record, tick, found := history.RecordAt(0, "doors", "north")
	if !found || tick != 0 || record.Data[0] != 0 {
		t.Fatalf("record at tick zero: %+v, %d, %v", record, tick, found)
	}
	record.Data[0] = 2
	record, _, _ = history.RecordAt(0, "doors", "north")
	if record.Data[0] != 0 {
		t.Fatal("a record read mutated past room state")
	}
	buffer.append(2, Frame{})
	if _, tick, found := history.RecordAt(3, "doors", "north"); found || tick != 2 {
		t.Fatalf("deleted record found at tick %d", tick)
	}
	if record, tick, found := history.RecordAt(0, "doors", "north"); !found || tick != 1 || record.Data[0] != 1 {
		t.Fatalf("oldest retained record: %+v, %d, %v", record, tick, found)
	}
}

func TestViewedActorExtrapolatesOnlyContinuousVisibleHistory(t *testing.T) {
	initial := Frame{Actors: []ActorState{{ID: 1}, {ID: 2, X: 19, Z: -12, Data: []byte{3}}}}
	h := newHistory(6, initial)
	h.append(3, Frame{Actors: []ActorState{{ID: 1}, {ID: 2, X: 7, Z: 0, Data: []byte{2}}}})
	cmd := Command{Actor: 1, View: &RenderView{FromTick: 0, ToTick: 3, ExtrapolationFraction: 2 * renderFractionScale}}
	actor, ok := cmd.ViewedActor(h, 2, nil)
	if !ok || actor.X != -1 || actor.Z != 8 || actor.Data[0] != 2 {
		t.Fatalf("projected %+v, %v", actor, ok)
	}
	actor, ok = cmd.ViewedActor(h, 2, func(_, other ActorState) bool { return other.Data[0] == 2 })
	if !ok || actor.X != 7 {
		t.Fatal("velocity crossed visibility boundary")
	}
	h.append(4, Frame{Actors: []ActorState{{ID: 1}}})
	cmd.View.ToTick = 4
	if _, ok := cmd.ViewedActor(h, 2, nil); ok {
		t.Fatal("extrapolated a removed actor")
	}
}

func TestViewedActorKeepsPredictionOriginLifetimesSeparate(t *testing.T) {
	const viewer, object = 1, 2
	input := Command{Actor: viewer, Sequence: 7}
	frame := func(x int32, origin *PredictionOrigin) Frame {
		return Frame{Actors: []ActorState{{ID: viewer}, {ID: object, X: x, Space: 3, MotionRevision: 7, Origin: origin}}}
	}
	history := newHistory(6, frame(4, input.PredictionOrigin(0)))
	history.append(1, frame(8, input.PredictionOrigin(0)))
	history.append(2, frame(20, input.PredictionOrigin(1)))
	history.append(3, frame(26, nil))

	for _, tc := range []struct {
		name string
		view RenderView
		want int32
	}{
		{"interpolate within a lifetime", RenderView{FromTick: 0, ToTick: 1, Fraction: 32768}, 6},
		{"extrapolate within a lifetime", RenderView{FromTick: 0, ToTick: 1, ExtrapolationFraction: 32768}, 10},
		{"hold old pose across replaced origin", RenderView{FromTick: 1, ToTick: 2, Fraction: 32768}, 8},
		{"hold new pose across replaced origin", RenderView{FromTick: 1, ToTick: 2, ExtrapolationFraction: 32768}, 20},
		{"hold old pose across missing origin", RenderView{FromTick: 2, ToTick: 3, Fraction: 32768}, 20},
		{"hold new pose across missing origin", RenderView{FromTick: 2, ToTick: 3, ExtrapolationFraction: 32768}, 26},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input.View = &tc.view
			if actor, found := input.ViewedActor(history, object, nil); !found || actor.X != tc.want {
				t.Fatalf("rewound position = %d, found = %t, want %d", actor.X, found, tc.want)
			}
		})
	}
}
