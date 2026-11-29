package netcode

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func TestReplayPrefixChecksEveryCompleteLine(t *testing.T) {
	var journal bytes.Buffer
	room, err := newRoom("replay", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 3)
	room.finish(nil)
	lines := bytes.SplitAfter(journal.Bytes(), []byte("\n"))
	prefix := bytes.Join(lines[:3], nil)
	var visited []Tick
	observer := func(tick Tick, _ Frame) error {
		visited = append(visited, tick)
		return nil
	}
	for _, tc := range []struct {
		name   string
		stream []byte
		want   ReplayReport
		bad    bool
	}{
		{"complete", journal.Bytes(), ReplayReport{LastTick: 3, Complete: true}, false},
		{"footer without newline", bytes.TrimSpace(journal.Bytes()), ReplayReport{LastTick: 3, Complete: true}, false},
		{"missing footer", bytes.Join(lines[:4], nil), ReplayReport{LastTick: 3}, false},
		{"partial final tick", bytes.Join([][]byte{prefix, lines[3][:15]}, nil), ReplayReport{LastTick: 2}, false},
		{"corrupt complete line", bytes.Join([][]byte{prefix, []byte("{\"Input\":\n")}, nil), ReplayReport{LastTick: 2}, true},
		{"corrupt final line", bytes.Join([][]byte{prefix, []byte("{bad")}, nil), ReplayReport{LastTick: 2}, true},
		{"tick gap", bytes.Join([][]byte{lines[0], lines[2]}, nil), ReplayReport{}, true},
		{"incorrect footer", bytes.Join([][]byte{prefix, lines[4]}, nil), ReplayReport{LastTick: 2}, true},
		{"trailing data", bytes.Join([][]byte{journal.Bytes(), lines[3]}, nil), ReplayReport{LastTick: 3}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			visited = nil
			report, err := ReplayPrefix(bytes.NewReader(tc.stream), makeTestWorld, observer)
			if report != tc.want || (err != nil) != tc.bad || len(visited) != int(report.LastTick)+1 {
				t.Fatalf("report %+v, error %v, observed ticks %v", report, err, visited)
			}
		})
	}
	var record journalRecord
	if err := json.Unmarshal(lines[3], &record); err != nil {
		t.Fatal(err)
	}
	record.Digest = "incorrect"
	bad, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	report, err := ReplayPrefix(bytes.NewReader(bytes.Join([][]byte{prefix, bad}, nil)), makeTestWorld, nil)
	var divergence *ReplayDivergence
	if !errors.As(err, &divergence) || divergence.Tick != 3 || divergence.Expected != record.Digest ||
		len(divergence.Actual) != 64 || report != (ReplayReport{LastTick: 2}) {
		t.Fatalf("divergence %+v, report %+v: %v", divergence, report, err)
	}
}

func TestReplayLoadsLargeAuthoredMapHeader(t *testing.T) {
	initial := bytes.Repeat([]byte("map "), (7<<20)/4)
	factory := func(data []byte) (World, error) {
		if !bytes.Equal(initial, data) {
			return nil, errors.New("lost authored map data")
		}
		return makeTestWorld(data)
	}
	var journal bytes.Buffer
	room, err := newRoom("large-map", RoomOptions{Config: DefaultRoomConfig(), Initial: initial, NewWorld: factory, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 1)
	room.finish(nil)
	if report, err := ReplayPrefix(&journal, factory, nil); err != nil || !report.Complete || report.LastTick != 1 {
		t.Fatalf("large map replay: %+v, %v", report, err)
	}
}

func TestRecordingRequiresNamedRuleset(t *testing.T) {
	var output bytes.Buffer
	if _, err := newRoom("missing-rules", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld, Record: &output}); err == nil || output.Len() != 0 {
		t.Fatal("recording opened without a ruleset")
	}
	header := journalHeader{Version: ProtocolVersion, Config: DefaultRoomConfig()}
	if err := json.NewEncoder(&output).Encode(header); err != nil {
		t.Fatal(err)
	}
	if _, err := (ReplayRulesets{"": makeTestWorld}).Verify(&output, nil, true); err == nil {
		t.Fatal("unlabelled journal accepted")
	}
}
