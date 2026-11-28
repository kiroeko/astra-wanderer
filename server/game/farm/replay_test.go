package farm

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
)

type idleTransport struct{}

func (idleTransport) Pump() error { return nil }
func (idleTransport) Read() (netcode.TransportEvent, bool, error) {
	return netcode.TransportEvent{}, false, nil
}
func (idleTransport) Send(netcode.Connection, []byte, netcode.Delivery) (bool, error) {
	return true, nil
}
func (idleTransport) Disconnect(netcode.Connection, bool) {}
func (idleTransport) Close() error                        { return nil }

func TestFarmJournalSupportsIndexedPlayback(t *testing.T) {
	cfg := netcode.DefaultServerConfig(nil)
	cfg.RequireReservations = true
	server, err := netcode.NewServer(idleTransport{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	var journal bytes.Buffer
	opts := netcode.RoomOptions{Config: netcode.DefaultRoomConfig(), Initial: []byte(`{"plots":{}}`), NewWorld: NewWorld,
		Ruleset: ReplayRuleset, Record: &journal}
	room, err := server.AddRoom("farm", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.OfferWorldState(1, []byte(`{"plots":{"1":{"planter":"gardener","ready_at":"2026-01-01T00:00:00Z"}}}`)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	for {
		tick, _ := room.State()
		if tick >= 6 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("farm did not advance")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	index, err := netcode.BuildReplayIndex(bytes.NewReader(journal.Bytes()), int64(journal.Len()), netcode.ReplayRulesets{ReplayRuleset: NewWorld}, 4)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	if err := index.ReadRange(4, 6, func(tick netcode.Tick, frame netcode.Frame) error {
		if len(frame.Records) != 1 || frame.Records[0].ID != "1" || !bytes.Contains(frame.Records[0].Data, []byte("gardener")) {
			t.Fatalf("lost saved crop at tick %d", tick)
		}
		count++
		return nil
	}); err != nil || count != 3 {
		t.Fatalf("farm seek frames=%d err=%v", count, err)
	}
}

func TestFarmCheckpointRestoresPlayerMembership(t *testing.T) {
	initial := []byte(`{"plots":{}}`)
	world, _ := NewWorld(initial)
	_, err := world.Step(netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{{Actor: 7, Join: true}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := world.(netcode.ReplayCheckpointWorld).SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	resumed, _ := NewWorld(initial)
	if err := resumed.(netcode.ReplayCheckpointWorld).RestoreReplayState(snapshot); err != nil {
		t.Fatal(err)
	}
	frame, err := resumed.Step(netcode.TickInput{Tick: 2}, nil)
	if err != nil || len(frame.Actors) != 1 || frame.Actors[0].ID != 7 {
		t.Fatalf("farm seek lost seated actor: %+v %v", frame, err)
	}
}
