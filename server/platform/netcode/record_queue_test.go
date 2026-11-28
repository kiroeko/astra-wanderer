package netcode

import (
	"bytes"
	"testing"
)

type stalledReplayWriter struct {
	bytes.Buffer
	started chan struct{}
	resume  chan struct{}
}

func (w *stalledReplayWriter) Write(p []byte) (int, error) {
	if w.Len() > 0 && w.started != nil {
		close(w.started)
		<-w.resume
		w.started = nil
	}
	return w.Buffer.Write(p)
}

func TestBackgroundRecordingKeepsVerifiedPrefixWhenFull(t *testing.T) {
	started := make(chan struct{})
	out := &stalledReplayWriter{started: started, resume: make(chan struct{})}
	room, err := newRoom("stall", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld,
		Record: out, RecordQueueSize: 1, Ruleset: "test/v1"})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 1)
	<-started
	advanceTest(t, room, 5)
	failedWhileRunning := room.Metrics().RecordingFailed && room.RecordingError() != nil
	close(out.resume)
	room.finish(nil)
	if !failedWhileRunning || room.tick != 6 {
		t.Fatalf("recording stalled room: tick %d, failure %v", room.tick, room.RecordingError())
	}
	report, err := ReplayPrefix(bytes.NewReader(out.Bytes()), makeTestWorld, nil)
	if err != nil || report.Complete || report.LastTick != 2 {
		t.Fatalf("prefix %+v: %v", report, err)
	}
}
