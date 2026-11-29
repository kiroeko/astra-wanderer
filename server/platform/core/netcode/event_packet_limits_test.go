package netcode

import (
	"strings"
	"testing"
)

func TestWorldEventCountAndReliablePacketBudgets(t *testing.T) {
	config := DefaultRoomConfig()
	if config.MaxEventsPerTick != 64 {
		t.Fatalf("default world event count changed to %d", config.MaxEventsPerTick)
	}
	fixture := func(count int, afterRecords bool) []WorldEvent {
		events := make([]WorldEvent, count)
		payload := make([]byte, MaxActionPayload)
		for i := range events {
			events[i] = WorldEvent{Kind: 1, Payload: payload, AfterRecords: afterRecords}
		}
		return events
	}
	input := TickInput{Tick: 1}
	if _, err := normalizeFrame(Frame{Events: fixture(config.MaxEventsPerTick+1, false)}, input, config); err == nil {
		t.Fatal("default room accepted excess events")
	}
	config.MaxEventsPerTick = MaxRoomEventsPerTick
	if err := config.Validate(); err != nil {
		t.Fatalf("maximum room event setting is invalid: %v", err)
	}
	maxImmediate := (MaxPacketBytes - eventEnvelopeBytes) / (eventItemOverheadBytes + MaxActionPayload)
	maxGated := (maxRecordEventPacketBytes - eventEnvelopeBytes) / (eventItemOverheadBytes + MaxActionPayload)
	for _, scenario := range []struct {
		name     string
		count    int
		gated    bool
		wantText string
	}{
		{"immediate", maxImmediate, false, "immediate world events exceed packet budget"},
		{"gated", maxGated, true, "record-dependent world events exceed packet budget"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			events := fixture(scenario.count+1, scenario.gated)
			if _, err := normalizeFrame(Frame{Events: events[:scenario.count]}, input, config); err != nil {
				t.Fatalf("rejected events that fit the packet: %v", err)
			}
			if _, err := normalizeFrame(Frame{Events: events}, input, config); err == nil || !strings.Contains(err.Error(), scenario.wantText) {
				t.Fatalf("incorrect error for an oversized packet: %v", err)
			}
		})
	}
	combined := append(fixture(maxImmediate, false), fixture(maxGated, true)...)
	if _, err := normalizeFrame(Frame{Events: combined}, input, config); err != nil {
		t.Fatalf("one reliable lane consumed another lane's packet budget: %v", err)
	}
}
