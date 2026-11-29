package netcode

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func denseProjectionTestRecords(count int, data []byte) []RoomRecord {
	records := make([]RoomRecord, 0, count)
	for i := range count {
		records = append(records, RoomRecord{Collection: "fixtures", ID: fmt.Sprintf("object-%03d.label", i), Data: data})
	}
	return records
}

func finishProjectionTestBaselines(t *testing.T, room *Room, peers ...*peer) {
	t.Helper()
	for range 64 {
		for _, p := range peers {
			for len(p.pages) > 0 {
				recvTest(t, p)
			}
		}
		pending := false
		for _, s := range room.seats {
			pending = pending || s.recordTransfer != nil
		}
		if !pending {
			return
		}
		advanceTest(t, room, 1)
	}
	t.Fatal("test baselines did not finish")
}

func TestRecordProjectionPriorityUsesObserverAndPreservesFairRotation(t *testing.T) {
	const firstChoice = "object-070.label"
	const secondChoice = "object-050.label"
	const private = "object-077.label"
	priority := func(receiver ActorState, record RoomRecord) RecordProjectionPriority {
		if record.ID == private && receiver.ID == 1 {
			t.Fatal("priority callback saw a record outside this player's ownership")
		}
		if receiver.ID == 1 && record.ID == firstChoice || receiver.ID == 2 && record.ID == secondChoice {
			return RecordProjectionHigh
		}
		return RecordProjectionLow
	}
	room, world := newProjectionPolicyTestRoom(t, 1, 1, nil, priority)
	value := []byte(`"` + strings.Repeat("x", 1000) + `"`)
	world.records = denseProjectionTestRecords(80, value)
	world.records[77].Owner = 2
	first, firstWelcome := joinTest(t, room, 1, "first", nil)
	second, secondWelcome := joinTest(t, room, 2, "second", nil)
	if !firstWelcome.RecordBaselinePending || !secondWelcome.RecordBaselinePending {
		t.Fatal("the test requires pending reliable baselines")
	}
	finishProjectionTestBaselines(t, room, first, second)
	advanceTest(t, room, 1) // Welcome itself never publishes a discardable projection.

	for _, check := range []struct {
		peer         *peer
		wanted       string
		other        string
		baselineTick uint64
	}{
		{first, firstChoice, secondChoice, firstWelcome.GetBaseline().GetTick()},
		{second, secondChoice, firstChoice, secondWelcome.GetBaseline().GetTick()},
	} {
		projection := takeRecordProjection(t, check.peer)
		seen := make(map[string]bool)
		for _, item := range projection.GetItems() {
			if seen[item.Key.Id] || item.AnchorTick != check.baselineTick || !bytes.Equal(item.Data, value) {
				t.Fatalf("duplicate or changed lifetime for projected key %s", item.Key.Id)
			}
			seen[item.Key.Id] = true
		}
		if !seen[check.wanted] || seen[check.other] || !seen["object-000.label"] {
			t.Fatalf("seat %d expected its own ranked field and fair prefix, got %v", check.peer.id, seen)
		}
	}
}

func TestPrioritizedProjectionFairnessSurvivesSlowPolling(t *testing.T) {
	visits := 0
	priority := func(_ ActorState, record RoomRecord) RecordProjectionPriority {
		visits++
		if record.ID >= "object-020.label" {
			return RecordProjectionHigh
		}
		return RecordProjectionLow
	}
	room, world := newProjectionPolicyTestRoom(t, 1, 1, nil, priority)
	const count = 400
	firstValue := []byte(`"` + strings.Repeat("x", 1000) + `"`)
	latestValue := []byte(`"` + strings.Repeat("y", 1000) + `"`)
	world.records = denseProjectionTestRecords(count, firstValue)
	p, welcome := joinTest(t, room, 1, "slow", nil)
	finishProjectionTestBaselines(t, room, p)

	seen := make(map[string]bool, count)
	anchorTick := welcome.Baseline.GetTick()
	for i := range count {
		// Leave the datagram pending for the following tick. It should keep
		// serving the same fair window while taking the current absolute values.
		advanceTest(t, room, 1)
		if i == 0 {
			world.records = denseProjectionTestRecords(count, latestValue)
		}
		visits = 0
		advanceTest(t, room, 1)
		if visits > rankProjectionScan {
			t.Fatalf("priority scanned %d fields with limit %d", visits, rankProjectionScan)
		}
		projection := takeRecordProjection(t, p)
		if projection.GetTick() != uint64(room.tick) {
			t.Fatalf("projection tick %d did not advance to %d", projection.GetTick(), room.tick)
		}
		for _, item := range projection.GetItems() {
			if item.AnchorTick != anchorTick || !bytes.Equal(item.Data, latestValue) {
				t.Fatalf("projection reused stale values or lifetimes: %v", item.Key)
			}
			seen[item.Key.Id] = true
		}
		if len(seen) == count {
			return
		}
	}
	t.Fatalf("only %d/%d fields got a turn under sustained priority", len(seen), count)
}
