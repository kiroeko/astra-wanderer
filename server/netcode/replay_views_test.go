package netcode

import (
	"bytes"
	"os"
	"testing"
)

func TestReplayViewsSeeksOrdinaryWorldAndRemovesCache(t *testing.T) {
	var journal bytes.Buffer
	dir := t.TempDir()
	room, err := newRoom("frames", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld, Record: &journal, Ruleset: "test/v1"})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 8)
	room.finish(nil)
	rules := ReplayRulesets{"test/v1": makeTestWorld}
	views, err := BuildReplayViews(bytes.NewReader(journal.Bytes()), rules, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer views.Close()
	if report := views.Report(); !report.Complete || report.LastTick != 8 {
		t.Fatalf("unexpected verification report: %+v", report)
	}
	for _, tick := range []Tick{8, 0, 3} {
		frame, err := views.FrameAt(tick)
		if err != nil || frame.Actors[0].X != int32(tick)*10 {
			t.Fatalf("tick %d: %+v %v", tick, frame, err)
		}
	}
	if _, err := views.FrameAt(9); err == nil {
		t.Fatal("read past recording")
	}
	if _, err := BuildReplayViews(bytes.NewReader(journal.Bytes()), ReplayRulesets{}, dir, false); err == nil {
		t.Fatal("accepted unregistered rules")
	}
	prefix := journal.Bytes()[:bytes.LastIndexByte(bytes.TrimSuffix(journal.Bytes(), []byte("\n")), '\n')+1]
	partial, err := BuildReplayViews(bytes.NewReader(prefix), rules, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if report := partial.Report(); report.Complete || report.LastTick != 8 {
		t.Fatalf("unexpected prefix: %+v", report)
	}
	if err := partial.Close(); err != nil {
		t.Fatal(err)
	}
	items, err := os.ReadDir(dir)
	if err != nil || len(items) != 1 {
		t.Fatalf("failed index left a temporary file: %v %v", items, err)
	}
}
