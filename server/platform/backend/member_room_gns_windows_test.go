//go:build windows && amd64

package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresPortalHandoffAcrossFailureBoundaries(t *testing.T) {
	library := os.Getenv("ASTRA_NATIVE_DLL")
	if library == "" {
		t.Skip("set ASTRA_NATIVE_DLL to run actual GNS room links")
	}
	store := testPostgresStore(t)
	survivorStore := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	lib, err := gns.Load(library)
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultRoomConfig()
	mode := Mode{Key: "portal-source", Name: "Source", Options: netcode.RoomOptions{
		Config: config, NewWorld: func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil },
	}, Checkpoint: func(_ Character, _ netcode.ActorState) (json.RawMessage, error) {
		return json.RawMessage(`{"experience":100,"safe_position":52}`), nil
	}}
	child := mode
	child.Key, child.Name, child.Parent = "portal-target", "Target", mode.Key
	cluster := rand.Text() + rand.Text()
	host := makePortalTestHost(t, ctx, store, lib, cluster, mode, child)
	survivor := makePortalTestHost(t, ctx, survivorStore, lib, cluster, mode, child)
	login, character := roomTestPlayer(t, ctx, store)
	caller := Identity{Account: Account{ID: login.ID}, SessionID: login.SessionID}
	character.roomAccess = roomAccessFor(caller)
	source, err := host.Create(ctx, caller.ID, roomdirectory.CreateRoom{Name: "Portal fixture", Mode: mode.Key}, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := host.Reserve(ctx, source.ID, []Character{character})
	if err != nil {
		t.Fatal(err)
	}
	dialPortalSeat(t, ctx, lib, ticket[0])
	plan := func(target string) func(MemberRoom) (LinkedTransfer, error) {
		return func(member MemberRoom) (LinkedTransfer, error) {
			if !member.HasActor {
				return LinkedTransfer{}, errors.New("waiting for the canonical source actor checkpoint")
			}
			return LinkedTransfer{Mode: target}, nil
		}
	}
	actorReady := func(room string) {
		t.Helper()
		analyticsEventually(t, ctx, func() bool {
			return host.WithMember(room, caller.ID, character.ID, func(member MemberRoom) error {
				_, err := plan(mode.Key)(member)
				return err
			}) == nil
		})
	}
	actorReady(source.ID)
	var originalMember MemberRoom
	if err := host.WithMember(source.ID, caller.ID, character.ID, func(member MemberRoom) error {
		originalMember = member
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	readMemberCharacter := func(member MemberRoom) (Character, error) {
		return InTx(ctx, store, func(tx *sql.Tx) (Character, error) {
			return host.LockPublicMemberCharacter(ctx, tx, member, caller, character.ID)
		})
	}
	if profile, err := readMemberCharacter(originalMember); err != nil || profile.ID != character.ID {
		t.Fatalf("connected public seat could not lock its character: %q, %v", profile.ID, err)
	}
	assertSeat := func(room string) {
		t.Helper()
		var actual string
		err := store.db.QueryRowContext(ctx, `SELECT room_id FROM hosted_seats WHERE character_id = $1`, character.ID).Scan(&actual)
		if err != nil || actual != room {
			t.Fatalf("durable seat = %q, want %q: %v", actual, room, err)
		}
	}
	var from = source.ID
	execute := func(request, portal, mode string) (admission.Grant, error) {
		t.Helper()
		return host.Transfer(ctx, from, caller, character.ID, portal, request, plan(mode))
	}
	execSQL := func(sql string) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	execSQL(`CREATE FUNCTION fail_test_passage() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected portal handoff failure'; END $$`)
	t.Cleanup(func() {
		_, _ = store.db.ExecContext(context.Background(), `DROP FUNCTION IF EXISTS fail_test_passage() CASCADE`)
	})
	execSQL(`CREATE TRIGGER fail_test_passage_prepare BEFORE INSERT ON room_passages FOR EACH ROW
		WHEN (NEW.request_key = 'portal-go') EXECUTE FUNCTION fail_test_passage()`)
	if grant, err := execute("portal-go", "gate", child.Key); err == nil || grant.Ticket != "" {
		t.Fatalf("prepare failure returned an issued ticket: %v, %v", grant, err)
	}
	assertSeat(source.ID)
	actorReady(source.ID)
	execSQL(`DROP TRIGGER fail_test_passage_prepare ON room_passages`)
	execSQL(`CREATE TRIGGER fail_test_passage_commit BEFORE UPDATE OF committed_at ON room_passages FOR EACH ROW
		EXECUTE FUNCTION fail_test_passage()`)
	if grant, err := execute("portal-go", "gate", child.Key); err == nil || grant.Ticket != "" {
		t.Fatalf("commit failure returned an issued ticket: %v, %v", grant, err)
	}
	assertSeat(source.ID)
	var committed bool
	if err := store.db.QueryRowContext(ctx, `SELECT committed_at IS NOT NULL FROM room_passages
		WHERE character_id = $1 AND request_key = 'portal-go'`, character.ID).Scan(&committed); err != nil || committed {
		t.Fatalf("fault did not retain the prepared receipt: %t, %v", committed, err)
	}
	room, _ := host.localRoom(source.ID)
	if len(room.Members()) != 0 {
		t.Fatalf("retired source still has a usable seat: %v", room.Members())
	}
	target, err := survivor.PassageRoute(ctx, source.ID, caller, character.ID, "gate", "portal-go")
	if err != nil || target == source.ID {
		t.Fatalf("second host could not route to current passage: %q, %v", target, err)
	}
	execSQL(`DROP TRIGGER fail_test_passage_commit ON room_passages`)
	if err := host.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	grant, err := execute("portal-go", "gate", child.Key)
	if err != nil || grant.Room.ID != target {
		t.Fatalf("same request did not recover after autonomous repair: %v, %v", grant, err)
	}
	replay, err := execute("portal-go", "gate", child.Key)
	if err != nil || replay.Ticket != grant.Ticket || replay.ExpiresAt != grant.ExpiresAt {
		t.Fatalf("replay did not return the original reservation: %v, %v", replay, err)
	}
	if _, err := execute("portal-go", "wrong-gate", child.Key); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting request payload returned %v", err)
	}
	assertSeat(target)
	if _, err := readMemberCharacter(originalMember); !errors.Is(err, ErrForbidden) {
		t.Fatalf("the old public seat could still settle after transferring: %v", err)
	}
	dialPortalSeat(t, ctx, lib, grant)
	actorReady(target)

	from = target
	execSQL(`CREATE TRIGGER fail_test_passage_commit BEFORE UPDATE OF committed_at ON room_passages FOR EACH ROW
		EXECUTE FUNCTION fail_test_passage()`)
	if grant, err := execute("portal-return", "return", mode.Key); err == nil || grant.Ticket != "" {
		t.Fatalf("critical return failure was not injected: %v, %v", grant, err)
	}
	assertSeat(target)
	if err := host.network.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second'
		WHERE id = $1`, host.node.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := survivor.PassageRoute(ctx, target, caller, character.ID, "return", "portal-return"); !errors.Is(err, errPassageReentry) {
		t.Fatalf("expired host did not resolve to safe re-entry: %v", err)
	}
	if _, err := survivor.PassageRoute(ctx, target, Identity{Account: Account{ID: caller.ID}, SessionID: rand.Text()},
		character.ID, "return", "portal-return"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a different login could resolve the receipt: %v", err)
	}
	reopened, err := survivor.Create(ctx, caller.ID, roomdirectory.CreateRoom{Name: "Re-entry fixture", Mode: mode.Key}, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	reentry, err := survivor.Reserve(ctx, reopened.ID, []Character{character})
	if err != nil {
		t.Fatal(err)
	}
	assertSeat(reopened.ID)
	saved, err := survivorStore.Character(ctx, caller.ID, character.ID)
	var progress struct {
		Experience   int `json:"experience"`
		SafePosition int `json:"safe_position"`
	}
	if err != nil || json.Unmarshal(saved.Save.Data, &progress) != nil || progress.Experience != 100 || progress.SafePosition != 52 {
		t.Fatalf("re-entry failed to preserve the safe position and progression: %s, %v", saved.Save.Data, err)
	}
	dialPortalSeat(t, ctx, lib, reentry[0])
}

func TestPostgresSlowPersonalActionKeepsOtherRoomAdmissionAvailable(t *testing.T) {
	library := os.Getenv("ASTRA_NATIVE_DLL")
	if library == "" {
		t.Skip("set ASTRA_NATIVE_DLL to run actual GNS room links")
	}
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	lib, err := gns.Load(library)
	if err != nil {
		t.Fatal(err)
	}
	mode := Mode{Key: "action-isolation", Name: "Personal world", PersonalWorld: true,
		PersonalAdmission: func(Character, *PersonalPosition) ([]byte, error) { return nil, nil },
		Options: netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
			NewWorld: func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }},
		Checkpoint: func(Character, netcode.ActorState) (json.RawMessage, error) { return nil, nil }}
	child := mode
	child.Key, child.Name, child.Parent = "action-isolation-child", "Child map", mode.Key
	host := makePortalTestHost(t, ctx, store, lib, rand.Text()+rand.Text(), mode, child)
	newWorld := func(ctx context.Context) (Identity, Character, admission.Grant, *disconnectGNSClient) {
		t.Helper()
		login, character := roomTestPlayer(t, ctx, store)
		caller := Identity{Account: login.Account, SessionID: login.SessionID}
		character.roomAccess = roomAccessFor(caller)
		view, err := host.create(ctx, caller.ID, roomdirectory.CreateRoom{Name: "Personal world", Mode: mode.Key, Personal: true, Unlisted: true}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		membership, err := store.beginPersonalVisit(ctx, view.WorldID, caller, character.ID)
		if err != nil {
			t.Fatal(err)
		}
		grants, err := host.reservePersonal(ctx, view.ID, []Character{character}, nil, &membership.personalReservation)
		if err != nil {
			t.Fatal(err)
		}
		grant := grants[0]
		ticket, err := base64.RawURLEncoding.DecodeString(grant.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		peer := dialDisconnectGNS(t, ctx, lib, grant.Room.Node.UDP, grant.Room.ID, ticket, nil)
		return caller, character, grant, peer
	}
	owner, character, first, _ := newWorld(ctx)
	blocker, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(ctx, `SELECT id FROM characters WHERE id = $1 FOR UPDATE`, character.ID); err != nil {
		t.Fatal(err)
	}

	fenced, finished := make(chan struct{}), make(chan error, 1)
	go func() {
		finished <- host.WithMember(first.Room.ID, owner.ID, character.ID, func(member MemberRoom) error {
			_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
				if err := host.FencePersonalAction(ctx, tx, member, owner, character.ID); err != nil {
					return struct{}{}, err
				}
				close(fenced)
				// A chest fences the visit before it locks the reward recipient.
				_, err := tx.ExecContext(ctx, `SELECT id FROM characters WHERE id = $1 FOR UPDATE`, character.ID)
				return struct{}{}, err
			})
			return err
		})
	}()
	select {
	case <-fenced:
	case err := <-finished:
		t.Fatalf("could not start the blocked gameplay transaction: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	faster, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := host.directory.renew(faster); err != nil {
		t.Fatalf("slow action blocked host lease renewal: %v", err)
	}
	other, explorer, second, peer := newWorld(faster)
	peer.endpoint.Disconnect(peer.connection, false)
	source, _ := host.localRoom(second.Room.ID)
	analyticsEventually(t, faster, func() bool { return source.Occupancy().Reconnecting == 1 })
	resumed := dialDisconnectGNS(t, faster, lib, second.Room.Node.UDP, second.Room.ID, nil, peer.welcome.ResumeToken)
	if resumed.welcome.ActorId != peer.welcome.ActorId || resumed.welcome.Baseline.Epoch != peer.welcome.Baseline.Epoch {
		t.Fatal("another room did not resume the original seat while the reward was stalled")
	}
	destination, err := host.Transfer(faster, second.Room.ID, other, explorer.ID, "gate", rand.Text(), func(MemberRoom) (LinkedTransfer, error) {
		return LinkedTransfer{Mode: child.Key}, nil
	})
	if err != nil || destination.Room.ParentRoom != second.Room.ID || destination.Room.WorldID != second.Room.WorldID {
		t.Fatalf("another room could not cross a portal during the stall: %+v, %v", destination.Room, err)
	}
	dialPortalSeat(t, faster, lib, destination)
	select {
	case err := <-finished:
		t.Fatalf("gameplay transaction finished before the injected lock released: %v", err)
	default:
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatalf("blocked action did not finish after the reward became available: %v", err)
	}
}

func makePortalTestHost(t *testing.T, ctx context.Context, store *Store, lib *gns.Library, cluster string, modes ...Mode) *Rooms {
	t.Helper()
	socket, err := lib.Listen("127.0.0.1:0", 8, true)
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(socket, config)
	if err != nil {
		_ = socket.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	rooms, err := NewRooms(network, roomdirectory.Node{ID: rand.Text(), API: "http://127.0.0.1:7080",
		UDP: fmt.Sprintf("127.0.0.1:%d", socket.Port()), DirectIP: true}, modes)
	if err != nil {
		t.Fatal(err)
	}
	if err := rooms.EnableCluster(ctx, store, cluster, HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rooms.ReleaseHost(context.Background()) })
	rooms.store = store
	go func() { _ = network.Run(ctx) }()
	return rooms
}

func dialPortalSeat(t *testing.T, ctx context.Context, lib *gns.Library, grant admission.Grant) {
	t.Helper()
	ticket, err := base64.RawURLEncoding.DecodeString(grant.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	_ = dialDisconnectGNS(t, ctx, lib, grant.Room.Node.UDP, grant.Room.ID, ticket, nil)
}
