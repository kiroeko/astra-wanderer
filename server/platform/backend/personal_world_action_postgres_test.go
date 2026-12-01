package backend

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresPersonalActionFencesCancelledAndRevokedSeats(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	newAccount := func() Account {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Explorer", Password: rand.Text()}, Player)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	owner := newAccount()
	visitor, character := roomTestPlayer(t, ctx, store)
	const mode = "expedition"
	world, err := store.openPersonalWorld(ctx, owner.ID, mode)
	if err != nil {
		t.Fatal(err)
	}
	room, host, generation := rand.Text(), rand.Text(), rand.Text()
	caller := Identity{Account: visitor.Account, SessionID: visitor.SessionID}
	exec(`INSERT INTO room_hosts(id,incarnation,api_origin,udp_endpoint,direct_ip,lease_until)
		VALUES($1,$2,'http://127.0.0.1:7080','127.0.0.1:7000',true,clock_timestamp()+interval '1 minute')`, host, generation)
	exec(`INSERT INTO hosted_rooms(id,host_id,owner_id,mode_key,world_id,unlisted,snapshot)
		VALUES($1,$2,$3,$4,$5,true,'{}'::jsonb)`, room, host, owner.ID, mode, world.ID)
	exec(`INSERT INTO personal_world_visitors(world_id,account_id,can_edit) VALUES($1,$2,false)`, world.ID, visitor.ID)
	exec(`INSERT INTO personal_world_memberships(character_id,world_id,session_id,token,room_id,host_id,host_incarnation)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, character.ID, world.ID, caller.SessionID, rand.Text(), room, host, generation)

	node := roomdirectory.Node{ID: host}
	directory := &roomDirectory{node: node, incarnation: generation}
	deadline := time.Now().Add(time.Minute)
	directory.deadline.Store(&deadline)
	rooms := &Rooms{store: store, node: node, directory: directory, placements: map[string]placement{character.ID: {account: visitor.ID}}}
	member := MemberRoom{Room: roomdirectory.RoomView{
		ID: room, WorldID: world.ID, CreateRoom: roomdirectory.CreateRoom{Mode: mode, Personal: true},
	}}
	fence := func(identity Identity) error {
		_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
			_, err := rooms.LockPersonalMemberCharacter(ctx, tx, member, identity, character.ID)
			return struct{}{}, err
		})
		return err
	}
	active := func() (bool, error) {
		p := PersonalRoom{rooms: rooms, Store: store, WorldID: world.ID, RoomID: room, Mode: mode}
		return InTx(ctx, store, func(tx *sql.Tx) (bool, error) {
			if err := p.Fence(ctx, tx); err != nil {
				return false, err
			}
			var worldID string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id=$1 FOR UPDATE`, world.ID).Scan(&worldID); err != nil {
				return false, err
			}
			current, err := p.ActiveContributors(ctx, tx, []string{character.ID})
			return current[character.ID], err
		})
	}
	check := func(want error, contributes bool) {
		t.Helper()
		if err := rooms.CheckPersonalMember(ctx, member, caller, character.ID); !errors.Is(err, want) {
			t.Fatalf("read authorization = %v, want %v", err, want)
		}
		if err := fence(caller); !errors.Is(err, want) {
			t.Fatalf("mutation authorization = %v, want %v", err, want)
		}
		if eligible, err := active(); eligible != contributes || err != nil {
			t.Fatalf("contributor eligibility = %v, %v; want %v", eligible, err, contributes)
		}
	}
	check(nil, true)
	foreignSession := caller
	foreignSession.SessionID = rand.Text()
	if err := fence(foreignSession); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("different session was allowed to settle this visit: %v", err)
	}

	// The hosting room and local lease remain active while delivery of the
	// eviction may be pending. A blank token is already authoritative.
	exec(`UPDATE personal_world_memberships SET token='' WHERE character_id=$1`, character.ID)
	check(ErrForbidden, false)
	exec(`UPDATE personal_world_memberships SET token=$2 WHERE character_id=$1`, character.ID, rand.Text())
	exec(`DELETE FROM personal_world_visitors WHERE world_id=$1 AND account_id=$2`, world.ID, visitor.ID)
	check(ErrForbidden, false)

	exec(`INSERT INTO personal_world_visitors(world_id,account_id,can_edit) VALUES($1,$2,false)`, world.ID, visitor.ID)
	exec(`UPDATE auth_sessions SET room_access_revoked=TRUE WHERE id=$1`, caller.SessionID)
	if err := fence(caller); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("action accepted after the existing visit's login was revoked: %v", err)
	}
	exec(`UPDATE room_hosts SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, host)
	if err := fence(caller); !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("locally active host with an expired database lease passed the fence: %v", err)
	}
}
