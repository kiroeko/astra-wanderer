package netcode

import (
	"bytes"
	"testing"
)

type recordTestWorld struct {
	*testWorld
	value []byte
}

func (w *recordTestWorld) Step(input TickInput, history History) (Frame, error) {
	frame, err := w.testWorld.Step(input, history)
	if input.WorldState != nil {
		w.value = input.WorldState.Data
	}
	frame.Records = []RoomRecord{
		{Collection: "plot", ID: "public", Data: w.value},
		{Collection: "plot", ID: "private", Owner: 1, Data: []byte("owner-only")},
	}
	if string(w.value) == "a" {
		frame.Records = append(frame.Records, RoomRecord{Collection: "plot", ID: "temporary"})
	}
	return frame, err
}

func TestRoomRecordsReplicateChangesAndRebuildOnReconnect(t *testing.T) {
	var journal bytes.Buffer
	factory := func([]byte) (World, error) {
		return &recordTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, value: []byte("a")}, nil
	}
	room, err := newRoom("records", RoomOptions{Config: DefaultRoomConfig(), NewWorld: factory, Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	defer room.world.Close()
	first, firstWelcome := joinTest(t, room, 1, "first", nil)
	second, secondWelcome := joinTest(t, room, 2, "second", nil)
	if records := firstWelcome.Records; len(records) != 3 || records[0].Key.Id != "private" {
		t.Fatalf("owner baseline: %v", records)
	}
	if records := secondWelcome.Records; len(records) != 2 || records[0].Key.Id != "public" {
		t.Fatalf("public baseline: %v", records)
	}
	data := []byte("b")
	if err := room.OfferWorldState(3, data); err != nil {
		t.Fatal(err)
	}
	data[0] = 'x'
	if err := room.OfferWorldState(2, []byte("stale")); err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 1)
	for _, receiver := range []*peer{first, second} {
		patch := recvTest(t, receiver).GetRecords()
		if patch.GetEpoch() != room.epoch || patch.GetTick() != 3 ||
			len(patch.Upserts) != 1 || patch.Upserts[0].Key.Id != "public" || string(patch.Upserts[0].Data) != "b" ||
			len(patch.Removed) != 1 || patch.Removed[0].Id != "temporary" {
			t.Fatalf("unexpected record patch: %v", patch)
		}
	}
	advanceTest(t, room, 1)
	if first.queuedReliable()+second.queuedReliable() != 0 {
		t.Fatal("unchanged records retransmitted on the next tick")
	}
	second.gone.Store(true)
	_, resume := joinTest(t, room, 3, "", secondWelcome.ResumeToken)
	if records := resume.Records; len(records) != 1 || string(records[0].Data) != "b" {
		t.Fatalf("reconnect records: %v", records)
	}
	if err := room.journal.finish(room.tick); err != nil {
		t.Fatal(err)
	}
	if tick, err := Replay(&journal, factory, nil); err != nil || tick != room.tick {
		t.Fatalf("replay stopped at %d: %v", tick, err)
	}
}

func TestRoomRecordsRejectInvalidFrames(t *testing.T) {
	key := RoomRecord{Collection: "plot", ID: "first"}
	for _, records := range [][]RoomRecord{
		{key, key},
		{{Collection: "plot", ID: "invalid key"}},
		{{Collection: "plot", ID: "big", Data: make([]byte, MaxRecordData+1)}},
	} {
		if _, err := normalizeRecords(records); err == nil {
			t.Fatal("accepted invalid world records")
		}
	}
}
