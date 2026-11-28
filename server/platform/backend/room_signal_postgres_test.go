package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
)

type signalFixture struct {
	idleWorld
	count byte
}

func (w *signalFixture) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{}
	for _, signal := range input.Signals {
		if len(signal.Payload) != 1 {
			frame.SignalResults = append(frame.SignalResults, netcode.RoomSignalResult{
				Payload: []byte("one byte required"), Rejected: true,
			})
			continue
		}
		w.count += signal.Payload[0]
		frame.SignalResults = append(frame.SignalResults, netcode.RoomSignalResult{Payload: []byte{w.count}})
	}
	return frame, nil
}

func TestPostgresTrustedRoomSignalAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	entry, host, httpServer := roomTestHosts(t, ctx, store)
	mode := host.modes["listing"]
	mode.Options.SignalNames = []string{"increment"}
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return new(signalFixture), nil }
	host.modes["listing"] = mode
	owner := roomTestSession(t, ctx, store, Player, "game")
	room, err := host.create(ctx, owner.ID, CreateRoom{Name: "Signal fixture", Mode: mode.Key}, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := entry.Signal(ctx, room.ID, "increment", []byte{2}); err != nil || len(result) != 1 || result[0] != 2 {
		t.Fatalf("forwarded signal did not reach the authoritative host: %v, %v", result, err)
	}
	if result, err := host.Signal(ctx, room.ID, "increment", []byte{3}); err != nil || len(result) != 1 || result[0] != 5 {
		t.Fatalf("local signal did not see the forwarded change: %v, %v", result, err)
	}
	if result, err := entry.Signal(ctx, room.ID, "increment", nil); !errors.Is(err, netcode.ErrSignalRejected) ||
		string(result) != "one byte required" {
		t.Fatalf("forwarded rejection or its payload lost: %q, %v", result, err)
	}
	if _, err := entry.Signal(ctx, room.ID, "unknown", nil); !errors.Is(err, netcode.ErrSignalUnsupported) {
		t.Fatalf("unsupported signal returned %v", err)
	}
	roomTestRequest(t, ctx, httpServer, http.MethodPost, "/internal/v1/rooms/"+room.ID+"/signals", owner.AccessToken,
		`{"name":"increment","payload":"BA=="}`, http.StatusForbidden, nil)
	if result, err := entry.Signal(ctx, room.ID, "increment", []byte{0}); err != nil || len(result) != 1 || result[0] != 5 {
		t.Fatalf("public session altered the authoritative state: %v, %v", result, err)
	}
}
