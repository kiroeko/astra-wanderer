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

func TestPostgresPersonalPassageMovesRecoveryRecordWithSeat(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	root := useMatchPolicy("personal-passage", MatchPolicy{})
	root.PersonalWorld = true
	root.PersonalAdmission = func(Character, *PersonalPosition) ([]byte, error) { return nil, nil }
	child := root
	child.Key, child.Parent, child.Name = "personal-child", root.Key, "Stone room"
	first, second, _, _ := roomTestHostsWithWorker(t, ctx, store, root, child)
	owner, _ := roomTestPlayer(t, ctx, store)
	guest, character := roomTestPlayer(t, ctx, store)
	guestIdentity := Identity{Account: guest.Account, SessionID: guest.SessionID}
	character.roomAccess = roomAccessFor(guestIdentity)
	source, err := first.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Source", Mode: root.Key, Personal: true, Unlisted: true}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	destination, err := first.linkedRoom(ctx, source, child.Key)
	if err != nil || destination.WorldID != source.WorldID || !destination.Personal {
		t.Fatalf("private child did not inherit the world: %+v, %v", destination, err)
	}
	canEdit := false
	if _, err := store.changePersonalVisitor(ctx, source.WorldID, owner.ID, guest.ID, &canEdit); err != nil {
		t.Fatal(err)
	}
	membership, err := store.beginPersonalVisit(ctx, source.WorldID, guestIdentity, character.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := first.directory.seats().ClaimPrepared(ctx, first.directory.seatAuthority(), source.ID, admissionMembers([]Character{character}),
		func(ctx context.Context, tx *sql.Tx) error {
			return first.recordPersonalReservationTx(ctx, tx, source.ID, membership.personalReservation, character, "")
		}); err != nil {
		t.Fatal(err)
	}
	other, err := store.openPersonalWorld(ctx, guest.ID, root.Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.beginPersonalVisit(ctx, other.ID, guestIdentity, character.ID, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("a live seat permitted its recovery record to be replaced with another world: %v", err)
	}
	intent := admission.Passage{Authority: first.directory.seatAuthority(), Account: guest.ID, Session: guest.SessionID,
		Character: character.ID, Request: "test", Portal: "gate", Source: source.ID, SourceEpoch: "0000000000000001",
		WorldID: source.WorldID, SourceActor: 7, Target: destination.ID, TargetEpoch: "0000000000000002",
		ReservationEnd: time.Now().Add(20 * time.Second).Truncate(time.Microsecond)}
	seats := first.directory.seats()
	withoutScope := intent
	withoutScope.WorldID = ""
	if err := seats.PreparePassage(ctx, withoutScope); !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("private passage accepted without world identity: %v", err)
	}
	if err := seats.PreparePassage(ctx, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := store.recoverPersonalVisit(ctx, source.WorldID, guestIdentity, character.ID, destination.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("uncommitted destination already authorized recovery: %v", err)
	}
	for range 2 {
		if err := seats.CommitPassage(ctx, intent); err != nil {
			t.Fatal(err)
		}
	}
	if held, err := second.directory.seats().Contains(ctx, destination.ID, character.ID); err != nil || !held {
		t.Fatalf("destination seat missing on another host: %v, %v", held, err)
	}
	if _, err := store.recoverPersonalVisit(ctx, source.WorldID, guestIdentity, character.ID, destination.ID); err != nil {
		t.Fatalf("destination room cannot be used to recover the party: %v", err)
	}
	if recovered, err := store.recoverPersonalVisit(ctx, source.WorldID, guestIdentity, character.ID, source.ID); err != nil || recovered.Room != destination.ID {
		t.Fatalf("lost portal response could not locate its committed destination: %+v, %v", recovered, err)
	}
	world, err := store.personalWorld(ctx, source.WorldID, guest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.joinPersonalWorld(ctx, world, guestIdentity, character, source.ID, "", nil, false); !errors.Is(err, errPersonalWorldRecovering) {
		t.Fatalf("a portal retry could start a competing replacement while the source host is alive: %v", err)
	}
	if err := first.savePersonalPosition(ctx, destination.ID, source.WorldID, child.Key, character.ID, PersonalPosition{X: 25, Z: -43}); err != nil {
		t.Fatal(err)
	}
	if p, err := store.personalPosition(ctx, source.WorldID, child.Key, character.ID); err != nil || p == nil || p.X != 25 || p.Z != -43 {
		t.Fatalf("visitor position was not saved in the destination world: %+v, %v", p, err)
	}
	if p, err := store.personalPosition(ctx, other.ID, child.Key, character.ID); err != nil || p != nil {
		t.Fatalf("visitor position leaked to their own world: %+v, %v", p, err)
	}
}

func TestPostgresPersonalWorldReapsRevokedReservation(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	mode := useMatchPolicy("personal-revoke", MatchPolicy{})
	mode.PersonalWorld = true
	mode.PersonalAdmission = func(Character, *PersonalPosition) ([]byte, error) { return nil, nil }
	_, host, _, _ := roomTestHostsWithWorker(t, ctx, store, mode)
	owner, _ := roomTestPlayer(t, ctx, store)
	guest, character := roomTestPlayer(t, ctx, store)
	identity := Identity{Account: guest.Account, SessionID: guest.SessionID}
	character.roomAccess = roomAccessFor(identity)
	view, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "World", Mode: mode.Key, Personal: true, Unlisted: true}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	canEdit := true
	if _, err := store.changePersonalVisitor(ctx, view.WorldID, owner.ID, guest.ID, &canEdit); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Reserve(ctx, view.ID, []Character{character}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an ordinary reservation accepted a private room ID: %v", err)
	}
	membership, err := store.beginPersonalVisit(ctx, view.WorldID, identity, character.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.reservePersonal(ctx, view.ID, []Character{character}, nil, &membership.personalReservation); err != nil {
		t.Fatal(err)
	}
	// Write the revoke without the HTTP kick to model unreachable host control traffic.
	if _, err := store.changePersonalVisitor(ctx, view.WorldID, owner.ID, guest.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := host.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if held, err := host.directory.seats().Contains(ctx, view.ID, character.ID); held || err != nil {
		t.Fatalf("the host retained a revoked reservation: %v, %v", held, err)
	}
	if _, err := store.recoverPersonalVisit(ctx, view.WorldID, identity, character.ID, view.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a revoked visitor retained recovery access: %v", err)
	}
}
