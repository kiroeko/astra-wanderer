package netcode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

type replaySeekWorld struct {
	*testWorld
	steps    *int
	revision int32
}

func (w *replaySeekWorld) InitialFrame() (Frame, error) {
	initial, err := w.testWorld.InitialFrame()
	initial.Actors[0].Z = w.revision
	return initial, err
}

func (w *replaySeekWorld) Step(input TickInput, history History) (Frame, error) {
	*w.steps = *w.steps + 1
	if input.Tick >= 3 {
		tick := input.Tick - 2
		state, actual, found := history.ActorAt(tick, targetID)
		if !found || actual != tick || state.X != int32(tick)*10 {
			return Frame{}, fmt.Errorf("missing rewind state at %d", tick)
		}
	}
	return w.testWorld.Step(input, history)
}

func (w *replaySeekWorld) SaveReplayState() ([]byte, error) { return json.Marshal(w.players) }
func (w *replaySeekWorld) RestoreReplayState(data []byte) error {
	return json.Unmarshal(data, &w.players)
}

func TestReplayRulesetAndIndexedSeek(t *testing.T) {
	steps := 0
	factory := func(revision int32) WorldFactory {
		return func([]byte) (World, error) {
			return &replaySeekWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, steps: &steps, revision: revision}, nil
		}
	}
	rules := ReplayRulesets{"steady/v1": factory(1), "swift/v1": factory(2)}
	var steadyRecording bytes.Buffer
	steady, err := newRoom("steady", RoomOptions{Config: DefaultRoomConfig(), NewWorld: rules["steady/v1"], Ruleset: "steady/v1", Record: &steadyRecording})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, steady, 1)
	steady.finish(nil)
	if report, err := rules.Verify(&steadyRecording, nil, false); err != nil || !report.Complete || report.LastTick != 1 {
		t.Fatalf("steady rules did not reproduce the recording: %+v, %v", report, err)
	}
	var recording bytes.Buffer
	room, err := newRoom("indexed", RoomOptions{Config: DefaultRoomConfig(), NewWorld: rules["swift/v1"], Ruleset: "swift/v1", Record: &recording})
	if err != nil {
		t.Fatal(err)
	}
	joinTest(t, room, 1, "one", nil)
	advanceTest(t, room, 11)
	room.finish(nil)
	data := recording.Bytes()
	var expected []string
	report, err := rules.Verify(bytes.NewReader(data), func(_ Tick, frame Frame) error { expected = append(expected, frameDigest(frame)); return nil }, false)
	if err != nil || report.LastTick != 12 || !report.Complete {
		t.Fatalf("verify: %+v %v", report, err)
	}
	if _, err := (ReplayRulesets{"steady/v1": factory(1)}).Verify(bytes.NewReader(data), nil, false); err == nil {
		t.Fatal("unknown ruleset accepted")
	}
	var drift *ReplayDivergence
	if _, err := (ReplayRulesets{"swift/v1": factory(1)}).Verify(bytes.NewReader(data), nil, false); !errors.As(err, &drift) || drift.Tick != 0 {
		t.Fatalf("initial ruleset drift: %v", err)
	}
	index, err := BuildReplayIndex(bytes.NewReader(data), int64(len(data)), rules, 4)
	if err != nil || index.LastTick() != 12 || index.Ruleset() != "swift/v1" {
		t.Fatalf("build index: %v", err)
	}
	for _, span := range [][3]Tick{{9, 11, 3}, {4, 4, 0}, {2, 5, 5}, {12, 12, 0}, {0, 0, 0}} {
		first, last, cost := span[0], span[1], span[2]
		var seen []Tick
		steps = 0
		err := index.ReadRange(first, last, func(tick Tick, frame Frame) error {
			if frameDigest(frame) != expected[tick] {
				return fmt.Errorf("different frame at %d", tick)
			}
			seen = append(seen, tick)
			return nil
		})
		if err != nil || len(seen) != int(last-first+1) || seen[0] != first || seen[len(seen)-1] != last || steps != int(cost) {
			t.Fatalf("read %d..%d: seen %v, steps %d want %d, err %v", first, last, seen, steps, cost, err)
		}
	}
	if err := index.ReadRange(10, 13, nil); err == nil {
		t.Fatal("invalid range accepted")
	}
	lines := bytes.Split(data, []byte("\n"))
	pos := bytes.Index(lines[10], []byte(expected[10]))
	if pos < 0 {
		t.Fatal("missing digest")
	}
	lines[10][pos] = '!'
	if err := index.ReadRange(10, 11, nil); !errors.As(err, &drift) || drift.Tick != 10 {
		t.Fatalf("seek failed to detect divergent output after checkpoint: %v", err)
	}
}
