package backend

import (
	"context"
	"database/sql"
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
	child := useMatchPolicy("listing-child", MatchPolicy{})
	child.Parent, child.Name = "listing", "Destination"
	first, second, _, _ := roomTestHostsWithWorker(t, ctx, store, child)
	player, character := roomTestPlayer(t, ctx, store)
	source, err := first.create(ctx, player.ID, roomdirectory.CreateRoom{Name: "Source", Mode: "listing"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	destination, err := first.linkedRoom(ctx, source, child.Key)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.directory.seats().Claim(ctx, first.directory.seatAuthority(), source.ID, admissionMembers([]Character{character})); err != nil {
		t.Fatal(err)
	}
	intent := admission.Passage{Authority: first.directory.seatAuthority(), Account: player.ID, Session: player.SessionID,
		Character: character.ID, Request: "test", Portal: "gate", Source: source.ID, SourceEpoch: "0000000000000001",
		SourceActor: 7, Target: destination.ID, TargetEpoch: "0000000000000002",
		ReservationEnd: time.Now().Add(20 * time.Second).Truncate(time.Microsecond)}
	seats := first.directory.seats()
	stale := intent
	stale.Authority = second.directory.seatAuthority()
	if err := seats.PreparePassage(ctx, stale); !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("a different host prepared this seat: %v", err)
	}
	if err := seats.CommitPassage(ctx, intent); !errors.Is(err, admission.ErrConflict) {
		t.Fatalf("a move without prepared intent succeeded: %v", err)
	}
	if err := seats.PreparePassage(ctx, intent); err != nil {
		t.Fatal(err)
	}
	conflicting := intent
	conflicting.SourceActor++
	if err := seats.PreparePassage(ctx, conflicting); !errors.Is(err, admission.ErrConflict) {
		t.Fatalf("changed actor replayed an earlier intent: %v", err)
	}
	if _, err := InTx(ctx, store, func(tx *sql.Tx) (admission.State, error) {
		return admission.Set(ctx, tx, child.Key, true)
	}); err != nil {
		t.Fatal(err)
	}
	another := intent
	another.Request = "second"
	if err := seats.PreparePassage(ctx, another); !errors.Is(err, admission.ErrPaused) {
		t.Fatalf("an intent crossed the destination admission pause: %v", err)
	}
	if err := seats.PreparePassage(ctx, intent); err != nil {
		t.Fatalf("pause rejected the already prepared intent: %v", err)
	}
	for range 2 {
		if err := seats.CommitPassage(ctx, intent); err != nil {
			t.Fatalf("same-host move or retry failed: %v", err)
		}
	}
	if held, err := seats.Contains(ctx, source.ID, character.ID); err != nil || held {
		t.Fatalf("old room retained a seat after transfer: %v, %v", held, err)
	}
	if held, err := second.directory.seats().Contains(ctx, destination.ID, character.ID); err != nil || !held {
		t.Fatalf("other host could not read the moved seat: %v, %v", held, err)
	}
}
