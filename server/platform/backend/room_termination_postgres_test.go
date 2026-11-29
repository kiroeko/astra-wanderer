package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type terminationFixtureWorld struct{ idleWorld }

func (w terminationFixtureWorld) Step(input netcode.TickInput, history netcode.History) (netcode.Frame, error) {
	frame, err := w.idleWorld.Step(input, history)
	if input.Termination != nil {
		frame.Events = []netcode.WorldEvent{{Kind: 1, Payload: []byte(input.Termination.Reason), Value: int32(input.Termination.DeadlineTick)}}
	}
	return frame, err
}

func TestPostgresRoomFamilyCloseProtectsLinkedPlayers(t *testing.T) {
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	started, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	childMode := Mode{Key: "close-child", Name: "Linked room", Parent: "listing", Options: netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), NewWorld: func([]byte) (netcode.World, error) {
			close(started)
			<-release
			return idleWorld{}, nil
		},
	}}
	_, worker, entry, _ := roomTestHostsWithWorker(t, ctx, store, childMode)
	owner := roomTestSession(t, ctx, store, Player, "game")
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	parent, err := worker.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Parent room", Mode: "listing"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	type childResult struct {
		view roomdirectory.RoomView
		err  error
	}
	result := make(chan childResult, 1)
	go func() {
		view, err := worker.linkedRoom(ctx, parent, childMode.Key)
		result <- childResult{view, err}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := worker.Close(ctx, parent.ID, owner.ID, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("parent closed during linked room startup: %v", err)
	}
	resume()
	var child roomdirectory.RoomView
	select {
	case opened := <-result:
		if opened.err != nil {
			t.Fatal(opened.err)
		}
		child = opened.view
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	runtime, found := worker.localRoom(child.ID)
	if !found {
		t.Fatal("linked room runtime is absent")
	}
	principal := rand.Text()
	if _, err := runtime.ReserveSeats(ctx, []netcode.Admission{{Principal: principal}}, 0); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/rooms/"+parent.ID, owner.AccessToken, "", http.StatusConflict, nil)
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/admin/rooms/"+parent.ID, admin.AccessToken, "", http.StatusConflict, nil)
	if exit, err := worker.linkedRoom(ctx, child, parent.Mode); err != nil || exit.ID != parent.ID {
		t.Fatalf("linked room lost its exit after a rejected close: %+v, %v", exit, err)
	}
	if err := runtime.Leave(ctx, principal); err != nil {
		t.Fatal(err)
	}
	_, wait, err := worker.beginRoomClose(ctx, parent.ID, owner.ID, false)
	if err != nil || !wait {
		t.Fatalf("empty family could not begin closing: %t, %v", wait, err)
	}
	if _, err := worker.linkedRoom(ctx, parent, childMode.Key); !errors.Is(err, netcode.ErrRoomLocked) {
		t.Fatalf("terminating parent reused its linked room: %v", err)
	}
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/rooms/"+parent.ID, owner.AccessToken, "", http.StatusNoContent, nil)
	for _, id := range []string{parent.ID, child.ID} {
		if worker.LocalRoomActive(id) {
			t.Fatalf("closed family room %s still has a runtime", id)
		}
		if _, err := roomdirectory.New(store.db).Get(ctx, id); !errors.Is(err, roomdirectory.ErrNotFound) {
			t.Fatalf("closed family room %s is still routable: %v", id, err)
		}
	}
}

func TestPostgresPlannedRoomTerminationAcrossHosts(t *testing.T) {
	store, observer := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	kind := "test-termination-" + rand.Text()
	if err := store.RegisterAnalyticsKinds(ctx, []string{kind}); err != nil {
		t.Fatal(err)
	}
	committed := make(chan netcode.RoomEvents, 16)
	mode := Mode{Key: "termination", Options: netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), NewWorld: func([]byte) (netcode.World, error) { return terminationFixtureWorld{}, nil },
		CommitEvents: func(ctx context.Context, batch netcode.RoomEvents) error {
			event := batch.Events[0]
			_, err := store.TrackAnalytics(ctx, AnalyticsEvent{Kind: kind, Key: batch.Room, Room: batch.Room,
				Properties: json.RawMessage(fmt.Sprintf(`{"reason":%q,"deadline_tick":%d}`, event.Payload, event.Value))})
			if err == nil {
				committed <- batch
			}
			return err
		},
	}}
	edge, worker, entry, _ := roomTestHostsWithWorker(t, ctx, store, mode)
	owner := roomTestSession(t, ctx, store, Player, "game")
	visitor := roomTestSession(t, ctx, store, Player, "game")
	create := func(name string) roomdirectory.RoomView {
		t.Helper()
		view, err := worker.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: name, Mode: mode.Key}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	readEvents := func(view roomdirectory.RoomView, reason netcode.RoomTerminationReason) {
		t.Helper()
		page, err := observer.ReadAnalytics(ctx, AnalyticsQuery{Kind: kind, Room: view.ID})
		if err != nil || len(page.Events) != 1 {
			t.Fatalf("room %s lacks a single durable final effect: %+v / %v", view.ID, page, err)
		}
		var properties struct {
			Reason       netcode.RoomTerminationReason `json:"reason"`
			DeadlineTick uint64                        `json:"deadline_tick"`
		}
		if err := json.Unmarshal(page.Events[0].Properties, &properties); err != nil || properties.Reason != reason || properties.DeadlineTick == 0 {
			t.Fatalf("incorrect durable close effect: %+v / %v", properties, err)
		}
	}
	removed := func(view roomdirectory.RoomView) {
		t.Helper()
		var present bool
		if err := observer.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM hosted_rooms WHERE id = $1)", view.ID).Scan(&present); err != nil || present {
			t.Fatalf("ended room %s remains in directory: %t / %v", view.ID, present, err)
		}
	}

	explicit := create("Explicit close")
	path := "/v1/rooms/" + explicit.ID
	roomTestRequest(t, ctx, entry, http.MethodDelete, path, visitor.AccessToken, "", 403, nil)
	roomTestRequest(t, ctx, entry, http.MethodDelete, path, owner.AccessToken, "", 204, nil)
	readEvents(explicit, netcode.RoomTerminationClosed)
	removed(explicit)

	rolledBack := create("Allocation rolled back")
	if err := edge.closeAllocated(ctx, rolledBack); err != nil {
		t.Fatal(err)
	}
	removed(rolledBack)
	page, err := observer.ReadAnalytics(ctx, AnalyticsQuery{Kind: kind, Room: rolledBack.ID})
	if err != nil || len(page.Events) != 0 {
		t.Fatalf("rolling back the allocation produced a planned termination effect: %+v / %v", page, err)
	}

	abandoned := create("Caller canceled")
	runtimeRoom, exists := worker.localRoom(abandoned.ID)
	if !exists {
		t.Fatal("missing worker runtime")
	}
	closeCall, cancelClose := context.WithCancel(ctx)
	defer cancelClose()
	result := make(chan error, 1)
	go func() { result <- worker.Close(closeCall, abandoned.ID, owner.ID, false) }()
	for waiting := true; waiting; {
		select {
		case notice := <-committed:
			waiting = notice.Room != abandoned.ID
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	cancelClose()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("request did not stop waiting on cancellation: %v", err)
	}
	select {
	case <-runtimeRoom.Done():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := worker.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	readEvents(abandoned, netcode.RoomTerminationClosed)
	removed(abandoned)

	first, second := create("Shutdown one"), create("Shutdown two")
	firstRoom, haveFirst := worker.localRoom(first.ID)
	secondRoom, haveSecond := worker.localRoom(second.ID)
	if !haveFirst || !haveSecond {
		t.Fatal("missing worker rooms")
	}
	if err := worker.BeginShutdown(ctx, time.Now().Add(500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if !worker.Draining() || firstRoom.Occupancy().Accepting || secondRoom.Occupancy().Accepting {
		t.Fatal("host grace accepted new reservations")
	}
	for _, room := range []*netcode.Room{firstRoom, secondRoom} {
		select {
		case <-room.Done():
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := worker.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	for _, view := range []roomdirectory.RoomView{first, second} {
		readEvents(view, netcode.RoomTerminationHostShutdown)
		removed(view)
	}
}
