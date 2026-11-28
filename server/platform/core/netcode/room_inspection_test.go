package netcode

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

type testInspectionWorld struct{ *testWorld }

func (w testInspectionWorld) RecordGrid() RecordGrid {
	return RecordGrid{CellSize: 1024}
}

func (w testInspectionWorld) InitialFrame() (Frame, error) {
	return Frame{Actors: []ActorState{{ID: targetID, Data: []byte("actor-only")}}, Records: []RoomRecord{
		{Collection: "city", ID: "gate", Data: []byte("open")},
		{Collection: "city", ID: "private", Owner: targetID, Data: []byte("owner-only")},
	}, RegionChanges: []RegionChange{{Record: RoomRecord{Collection: "city", ID: "hidden", Data: []byte("region-only")}}}}, nil
}

func TestRoomInspectionProtectsAuthoritativeSourcesAndIsolation(t *testing.T) {
	var calls int
	project := func(source RoomInspectionSource) (map[string]any, error) {
		calls++
		if _, found := source.PublicRecord("city", "private"); found {
			return nil, errors.New("owner record reached projector")
		}
		if _, found := source.PublicRecord("city", "hidden"); found {
			return nil, errors.New("regional record reached projector")
		}
		status, exists := source.PublicRecord("city", "gate")
		if !exists {
			return map[string]any{}, nil
		}
		value := string(status)
		status[0] = '!'
		return map[string]any{"gate": value}, nil
	}
	options := RoomOptions{Config: DefaultRoomConfig(), InspectState: project, NewWorld: func([]byte) (World, error) {
		return testInspectionWorld{&testWorld{}}, nil
	}}
	room, err := newRoom("inspect", options)
	if err != nil {
		t.Fatal(err)
	}
	view, err := room.Inspect(false)
	if err != nil || view.Tick != 0 || view.Epoch != room.Epoch() || view.ActorCount != 1 || view.RecordCount != 2 ||
		view.RegionalRecordCount != 1 || !view.StateAvailable || view.State != nil || calls != 0 {
		t.Fatalf("summary was incomplete or called the projector: %+v %v calls=%d", view, err, calls)
	}
	for range 2 {
		view, err = room.Inspect(true)
		if err != nil || string(view.State) != `{"gate":"open"}` || len(view.Truncated) != 0 {
			t.Fatalf("projection did not stay isolated from the frame: %+v %v", view, err)
		}
	}
	room.finish(nil)
	if _, err := room.Inspect(true); !errors.Is(err, ErrRoomClosed) || calls != 2 {
		t.Fatalf("closed room served a projection or invoked the projector: %v calls=%d", err, calls)
	}

	options.VisibleRecord = func(ActorState, RoomRecord) bool { return false }
	filtered, err := newRoom("filtered", options)
	if err != nil {
		t.Fatal(err)
	}
	defer filtered.finish(nil)
	if view, err := filtered.Inspect(true); err != nil || string(view.State) != `{}` {
		t.Fatalf("custom visibility was bypassed: %+v %v", view, err)
	}

	options.InspectState = nil
	plain, err := newRoom("plain", options)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.finish(nil)
	if view, err := plain.Inspect(true); err != nil || view.StateAvailable || view.State != nil {
		t.Fatalf("undesignated room payload was exposed: %+v %v", view, err)
	}
}

func TestRoomInspectionSanitizesProjectionAndBoundsCycles(t *testing.T) {
	loop := map[string]any{}
	loop["self"] = loop
	project := func(RoomInspectionSource) (map[string]any, error) {
		return map[string]any{"nested": map[string]any{
			"/key~":       []any{strings.Repeat("x", 1025), 812},
			"nonfinite":   math.Inf(1),
			"control":     "before\u0000after",
			"opaque":      []byte("must not be base64 encoded"),
			"invalid key": "must not appear in a path",
		}, "loop": loop, "normal": "建房"}, nil
	}
	data, paths, err := projectRoomInspection(project, RoomInspectionSource{Tick: 7})
	if err != nil || !slices.Equal(paths, []string{
		"/loop/self/self/self/self/self/self", "/nested/~1key~0/0", "/nested/control", "/nested", "/nested/nonfinite", "/nested/opaque",
	}) {
		t.Fatalf("sanitizer did not produce stable pointer paths: %q %v", paths, err)
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil || result["normal"] != "建房" ||
		bytes.Contains(data, []byte("invalid key")) || bytes.Contains(data, []byte("before")) {
		t.Fatalf("projection kept unsafe data or lost a valid value: %s %v", data, err)
	}
	giant := func(RoomInspectionSource) (map[string]any, error) {
		items := make([]any, 64)
		for i := range items {
			items[i] = strings.Repeat("<", 1024)
		}
		return map[string]any{"items": items}, nil
	}
	if data, paths, err := projectRoomInspection(giant, RoomInspectionSource{}); err != nil || string(data) != `{}` || !slices.Equal(paths, []string{""}) {
		t.Fatalf("projection exceeded its encoded byte budget: bytes=%d paths=%q error=%v", len(data), paths, err)
	}
}

func TestRoomInspectionProjectorDoesNotBlockTicksOrCloseRoom(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	cause := errors.New("inspection fixture failed")
	room, err := newRoom("resilient-inspect", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld,
		InspectState: func(RoomInspectionSource) (map[string]any, error) {
			close(started)
			<-release
			panic(cause)
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer room.finish(nil)
	result := make(chan error, 1)
	go func() {
		_, err := room.Inspect(true)
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("inspection fixture did not reach its projector")
	}
	advanced := make(chan error, 1)
	go func() { advanced <- room.advance(t.Context()) }()
	select {
	case err := <-advanced:
		close(release)
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(release)
		<-advanced
		t.Fatal("a blocked inspection prevented the room from committing a tick")
	}
	expectRoomPanic(t, <-result, "project room inspection", cause)
	advanceTest(t, room, 1)
	if tick, _ := room.State(); tick != 2 || room.Closed() || room.Err() != nil {
		t.Fatalf("projector failure changed the room lifecycle: tick=%d err=%v", tick, room.Err())
	}
}
