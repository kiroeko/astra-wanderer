package backend

import (
	"encoding/json"
	"slices"
	"testing"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestRoomLobbyCoalescesMissedFrames(t *testing.T) {
	room := func(id string) roomdirectory.RoomView { return roomdirectory.RoomView{ID: id} }
	first, err := buildRoomLobbyFrame([]roomdirectory.RoomView{room("one"), room("two")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	same, err := buildRoomLobbyFrame([]roomdirectory.RoomView{room("one"), room("two")}, first)
	if err != nil || same != first {
		t.Fatalf("unchanged results produced an update: %v %v", same, err)
	}
	second, err := buildRoomLobbyFrame([]roomdirectory.RoomView{room("two"), room("three")}, first)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := buildRoomLobbyFrame([]roomdirectory.RoomView{room("three"), room("four")}, second)
	if err != nil {
		t.Fatal(err)
	}
	event, data := latest.eventSince(second.revision)
	var patch struct {
		Upsert []roomdirectory.RoomView
		Remove []string
		Order  []string
	}
	if err := json.Unmarshal(data, &patch); err != nil || event != "rooms_patch" ||
		len(patch.Upsert) != 1 || patch.Upsert[0].ID != "four" || !slices.Equal(patch.Remove, []string{"two"}) ||
		!slices.Equal(patch.Order, []string{"three", "four"}) {
		t.Fatalf("consecutive revisions did not produce the expected patch: %s %s %v", event, data, err)
	}
	event, data = latest.eventSince(first.revision)
	var snapshot struct {
		Rooms []roomdirectory.RoomView
	}
	if err := json.Unmarshal(data, &snapshot); err != nil || event != "rooms_snapshot" ||
		len(snapshot.Rooms) != 2 || snapshot.Rooms[0].ID != "three" || snapshot.Rooms[1].ID != "four" {
		t.Fatalf("missed revisions did not produce a complete replacement: %s %s %v", event, data, err)
	}
}
