package backend

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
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
	if err := first.directory.seats().Claim(ctx, first.directory.seatAuthority(), source.ID, admissionMembers([]Character{character})); err != nil {
		t.Fatal(err)
	}
	if err := second.directory.seats().Move(ctx, second.directory.seatAuthority(), character.ID, source.ID, remote.ID); !errors.Is(err, admission.ErrConflict) {
		t.Fatalf("a different host moved this seat: %v", err)
	}
	for range 2 {
		if err := first.directory.seats().Move(ctx, first.directory.seatAuthority(), character.ID, source.ID, destination.ID); err != nil {
			t.Fatalf("same-host move or retry failed: %v", err)
		}
	}
	if held, err := first.directory.seats().Contains(ctx, source.ID, character.ID); err != nil || held {
		t.Fatalf("old room retained a seat after transfer: %v, %v", held, err)
	}
	if held, err := second.directory.seats().Contains(ctx, destination.ID, character.ID); err != nil || !held {
		t.Fatalf("other host could not read the moved seat: %v, %v", held, err)
	}
}
