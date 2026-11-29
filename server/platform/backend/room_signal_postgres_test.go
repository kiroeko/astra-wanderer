package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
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
	room, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Signal fixture", Mode: mode.Key}, rand.Text(), false)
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

type operationTraceLog chan []byte

func (w operationTraceLog) Write(line []byte) (int, error) {
	select {
	case w <- bytes.Clone(line):
	default:
	}
	return len(line), nil
}

func TestPostgresOperationTraceCrossesTrustedRoomSignal(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy("trace-"+rand.Text(), MatchPolicy{})
	mode.Options.SignalNames = []string{"increment"}
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return new(signalFixture), nil }
	logger := func(output operationTraceLog) *slog.Logger {
		return slog.New(slog.NewJSONHandler(output, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	residentLog, entryLog := make(operationTraceLog, 8), make(operationTraceLog, 8)
	worker, _, _ := lateRoomTestHost(t, ctx, store, key, mode, "", func(a *API) http.Handler {
		a.logger = logger(residentLog)
		return a
	})
	entry := httptest.NewUnstartedServer(nil)
	t.Cleanup(entry.Close)
	entryRooms, err := NewRooms(nil, roomdirectory.Node{ID: rand.Text(), Role: roomdirectory.NodeMatchmaker, API: "http://" + entry.Listener.Addr().String()}, []Mode{mode})
	if err != nil {
		t.Fatal(err)
	}
	if err := publishTestCluster(ctx, entryRooms, store, key, HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = entryRooms.ReleaseHost(context.Background()) })
	player := roomTestSession(t, ctx, store, Player, "game")
	room, err := worker.Create(ctx, player.ID, roomdirectory.CreateRoom{Name: "Trace fixture", Mode: mode.Key}, "")
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 3)
	operation := fixtureOperation("fixture.trace", func(ctx context.Context, caller OperationCaller, request operationFixtureInput) (operationFixtureOutput, error) {
		seen <- OperationTraceID(ctx)
		if caller.ActorAccountID != player.ID {
			return operationFixtureOutput{}, ErrForbidden
		}
		reply, err := entryRooms.Signal(ctx, room.ID, "increment", []byte{byte(request.Amount)})
		if err != nil {
			return operationFixtureOutput{}, err
		}
		return operationFixtureOutput{Amount: int64(reply[0])}, nil
	})
	hook := NewOperationHook[operationFixtureInput, operationFixtureOutput]("fixture.trace",
		func(ctx context.Context, _ OperationCaller, _ *operationFixtureInput) error {
			seen <- OperationTraceID(ctx)
			return nil
		},
		func(ctx context.Context, _ OperationCaller, _ operationFixtureInput, _ operationFixtureOutput) error {
			seen <- OperationTraceID(ctx)
			return nil
		})
	api, err := NewAPI(store, entryRooms, APIOptions{Logger: logger(entryLog), Operations: []Operation{operation}, OperationHooks: []OperationHook{hook},
		Templates: []CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	entry.Config.Handler = api
	entry.Start()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, entry.URL+"/v1/rpc/fixture.trace", bytes.NewBufferString(`{"amount":2}`))
	if err != nil {
		t.Fatal(err)
	}
	const supplied = "AAAAAAAAAAAAAAAAAAAAAAAAAA"
	request.Header.Set("Authorization", "Bearer "+player.AccessToken)
	request.Header.Set("X-Request-ID", supplied)
	response, err := entry.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result operationFixtureOutput
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != 200 || result.Amount != 2 {
		t.Fatalf("real operation failed to signal the room: %s, %+v, %v", response.Status, result, err)
	}
	var correlation string
	for i := range 3 {
		select {
		case observed := <-seen:
			if i == 0 {
				correlation = observed
			}
			if !validOperationTrace(observed) || observed != correlation || observed == supplied {
				t.Fatalf("invalid or changed correlation across operation callbacks: %q", observed)
			}
		case <-ctx.Done():
			t.Fatalf("operation callback missing: %v", ctx.Err())
		}
	}
	assertLog := func(output operationTraceLog, want string) {
		t.Helper()
		for {
			select {
			case line := <-output:
				var record struct {
					Message string `json:"msg"`
					TraceID string `json:"trace_id"`
				}
				if err := json.Unmarshal(line, &record); err != nil {
					t.Fatal(err)
				}
				if record.Message != want {
					continue
				}
				if record.TraceID != correlation || bytes.Contains(line, []byte(player.AccessToken)) || bytes.Contains(line, []byte(supplied)) {
					t.Fatalf("correlation or credential boundary failed in %s", want)
				}
				return
			case <-ctx.Done():
				t.Fatalf("missing %s log: %v", want, ctx.Err())
			}
		}
	}
	assertLog(entryLog, "Run server operation")
	assertLog(residentLog, "Dispatch room signal")
	alreadyCanceled, stop := context.WithCancel(ctx)
	stop()
	if _, err := entryRooms.Signal(alreadyCanceled, room.ID, "increment", []byte{9}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled signal was accepted: %v", err)
	}
	if result, err := entryRooms.Signal(ctx, room.ID, "increment", []byte{0}); err != nil || !bytes.Equal(result, []byte{2}) {
		t.Fatalf("canceled signal changed the authority: %v, %v", result, err)
	}
}
