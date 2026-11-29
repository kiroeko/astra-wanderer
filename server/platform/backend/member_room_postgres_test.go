package backend

import (
	"context"
	"errors"
	"testing"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresMemberRoomSeatTransferAndReplay(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, second, _ := roomTestHosts(t, ctx, store)
	player, character := roomTestPlayer(t, ctx, store)
	create := func(host *Rooms, name string) roomdirectory.RoomView {
		t.Helper()
		room, err := host.create(ctx, player.ID, roomdirectory.CreateRoom{Name: name, Mode: "listing"}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return room
	}
	source, destination, remote := create(first, "Source"), create(first, "Destination"), create(second, "Remote")
	if err := first.directory.claim(ctx, source.ID, []Character{character}); err != nil {
		t.Fatal(err)
	}
	if err := second.directory.moveSeat(ctx, character.ID, source.ID, remote.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("a different host moved this seat: %v", err)
	}
	for range 2 {
		if err := first.directory.moveSeat(ctx, character.ID, source.ID, destination.ID); err != nil {
			t.Fatalf("same-host move or retry failed: %v", err)
		}
	}
	if held, err := first.directory.hasSeat(ctx, source.ID, character.ID); err != nil || held {
		t.Fatalf("old room retained a seat after transfer: %v, %v", held, err)
	}
	if held, err := second.directory.hasSeat(ctx, destination.ID, character.ID); err != nil || !held {
		t.Fatalf("other host could not read the moved seat: %v, %v", held, err)
	}
}
