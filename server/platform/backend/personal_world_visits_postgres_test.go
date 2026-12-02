package backend

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresWorldVisitApprovalIsConsumedByOneAdmission(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	owner, _ := roomTestPlayer(t, ctx, store)
	guest, first := roomTestPlayer(t, ctx, store)
	second, err := store.CreateCharacter(ctx, guest.ID, "Second visitor", first.Template, first.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	world, err := InTx(ctx, store, func(tx *sql.Tx) (worlds.Snapshot, error) {
		return worlds.OpenTx(ctx, tx, owner.ID, "approval-race", true, []byte(`{}`))
	})
	if err != nil {
		t.Fatal(err)
	}
	approve := func() {
		t.Helper()
		_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
			if err := admission.RequestVisitTx(ctx, tx, world.ID, guest.ID, ""); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, admission.ResolveVisitTx(ctx, tx, world.ID, owner.ID, guest.ID, "", true)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	approve()
	type result struct {
		character  string
		membership worldMembership
		err        error
	}
	joined := make(chan result, 2)
	for _, character := range []string{first.ID, second.ID} {
		go func() {
			membership, err := store.beginPersonalVisit(ctx, world.ID, guest.Identity, character, "")
			joined <- result{character: character, membership: membership, err: err}
		}()
	}
	var admitted result
	for range 2 {
		outcome := <-joined
		if outcome.err == nil {
			if admitted.character != "" {
				t.Fatal("one approval issued two distinct memberships")
			}
			admitted = outcome
		} else if !errors.Is(outcome.err, ErrForbidden) {
			t.Fatalf("unexpected competing visit result: %v", outcome.err)
		}
	}
	if admitted.membership.Token == "" {
		t.Fatal("neither admission could consume the approval")
	}
	retry, err := store.beginPersonalVisit(ctx, world.ID, guest.Identity, admitted.character, "")
	if err != nil || retry != admitted.membership {
		t.Fatalf("the same in-progress visit could not resume reservation: %+v (%v)", retry, err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE personal_world_memberships SET visit_approved_until=statement_timestamp()-INTERVAL '1 second'
		WHERE character_id=$1`, admitted.character); err != nil {
		t.Fatal(err)
	}
	if _, err := store.beginPersonalVisit(ctx, world.ID, guest.Identity, admitted.character, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an expired, unseated membership could still reserve: %v", err)
	}
	approve()
	if next, err := store.beginPersonalVisit(ctx, world.ID, guest.Identity, admitted.character, ""); err != nil || next.Token == admitted.membership.Token {
		t.Fatalf("fresh approval did not issue a fresh visit: %+v (%v)", next, err)
	}

	const room = "approval-room"
	host := roomdirectory.HostRegistration{
		Node:        roomdirectory.Node{ID: rand.Text(), Role: roomdirectory.NodeCombined, API: "http://127.0.0.1:8080", UDP: "127.0.0.1:7777", DirectIP: true},
		Incarnation: rand.Text(), Lease: 12 * time.Second, Modes: []string{"approval-race"},
		MaxRooms: 1, MaxConnections: 2, Fingerprints: map[string]string{},
	}
	_, err = InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		if err := roomdirectory.RegisterHostTx(ctx, tx, host); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE personal_world_memberships SET room_id=$2,host_id=$3,host_incarnation=$4
			WHERE character_id=$1`, admitted.character, room, host.Node.ID, host.Incarnation); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE room_hosts SET lease_until=statement_timestamp()-INTERVAL '1 second'
			WHERE id=$1`, host.Node.ID); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, roomdirectory.SweepExpiredHostsTx(ctx, tx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if visit, err := store.recoverPersonalVisit(ctx, world.ID, guest.Identity, admitted.character, room); err != nil || visit.RecoverFrom != room {
		t.Fatalf("pruning the failed host did not preserve a bounded recovery: %+v (%v)", visit, err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE personal_world_memberships SET recover_until=statement_timestamp()-INTERVAL '1 second'
		WHERE character_id=$1`, admitted.character); err != nil {
		t.Fatal(err)
	}
	if _, err := store.recoverPersonalVisit(ctx, world.ID, guest.Identity, admitted.character, room); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the old visit could recover after its deadline: %v", err)
	}
}

func TestPostgresDirectVisitExpiresAndRevokesWithFriendship(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	owner, _ := roomTestPlayer(t, ctx, store)
	guest, character := roomTestPlayer(t, ctx, store)
	if err := store.RequestFriend(ctx, owner.ID, guest.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptFriend(ctx, guest.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	world, err := InTx(ctx, store, func(tx *sql.Tx) (worlds.Snapshot, error) {
		world, err := worlds.OpenTx(ctx, tx, owner.ID, "direct-friend", true, []byte(`{}`))
		if err != nil {
			return worlds.Snapshot{}, err
		}
		_, err = admission.SetVisitPolicyTx(ctx, tx, world.ID, owner.ID, worlds.FriendsMayVisit)
		return world, err
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.beginPersonalVisit(ctx, world.ID, guest.Identity, character.ID, "")
	if err != nil || first.Token == "" {
		t.Fatalf("friend could not obtain a direct visit without approval: %+v (%v)", first, err)
	}
	const room = "lost-friend-room"
	db := store.DB()
	if _, err := db.ExecContext(ctx, `UPDATE personal_world_memberships SET room_id=$2,host_id='retired',host_incarnation='previous',
		recover_until=statement_timestamp()+interval '10 seconds' WHERE character_id=$1`, character.ID, room); err != nil {
		t.Fatal(err)
	}
	if visit, err := store.recoverPersonalVisit(ctx, world.ID, guest.Identity, character.ID, room); err != nil || visit.Token != first.Token {
		t.Fatalf("direct visit could not resume within the host recovery window: %+v (%v)", visit, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE personal_world_memberships SET recover_until=statement_timestamp()-interval '1 second'
		WHERE character_id=$1`, character.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.recoverPersonalVisit(ctx, world.ID, guest.Identity, character.ID, room); !errors.Is(err, ErrNotFound) {
		t.Fatalf("direct visit recovered after the retired host's deadline: %v", err)
	}
	if err := roomdirectory.New(db).EndExpiredVisits(ctx); err != nil {
		t.Fatal(err)
	}
	fresh, err := store.beginPersonalVisit(ctx, world.ID, guest.Identity, character.ID, "")
	if err != nil || fresh.Token == "" || fresh.Token == first.Token {
		t.Fatalf("a new direct visit could not replace the expired visit: %+v (%v)", fresh, err)
	}
	if err := store.RemoveFriends(ctx, owner.ID, []string{guest.ID}); err != nil {
		t.Fatal(err)
	}
	var token string
	if err := db.QueryRowContext(ctx, `SELECT token FROM personal_world_memberships WHERE character_id=$1`, character.ID).
		Scan(&token); err != nil || token != "" {
		t.Fatalf("friend removal left an unused direct reservation: %q (%v)", token, err)
	}
	if _, err := store.beginPersonalVisit(ctx, world.ID, guest.Identity, character.ID, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a former friend could still create a direct visit: %v", err)
	}
}
