package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
	"google.golang.org/protobuf/proto"
)

type personalRecoveryFixture struct {
	store        *Store
	source       *Rooms
	replacement  *Rooms
	transport    *lateRoomWire
	view         roomdirectory.RoomView
	room         *netcode.Room
	players      [2]Identity
	characters   [2]Character
	commitErrors chan error
}

const personalRecoveryChild = "recoverable-world-child"

func preparePersonalRecoveryFixture(t *testing.T, ctx context.Context, mutatesWorld bool, pendingResults func(string) (bool, []netcode.Tick)) personalRecoveryFixture {
	t.Helper()
	f := personalRecoveryFixture{store: testPostgresStore(t), commitErrors: make(chan error, 1)}
	mode := Mode{Key: "recoverable-world", PersonalWorld: true,
		PendingRoomResults: pendingResults,
		PersonalAdmission:  func(Character, *PersonalPosition) ([]byte, error) { return nil, nil },
		Options: netcode.RoomOptions{Ruleset: "recovery-world/v1", Config: netcode.DefaultRoomConfig(),
			Recovery: &netcode.RoomRecovery{}, NewWorld: func([]byte) (netcode.World, error) { return &recoveryTestWorld{}, nil }}}
	mode.PreparePersonalRoom = func(ctx context.Context, scope PersonalRoom, options netcode.RoomOptions) (netcode.RoomOptions, error) {
		if !scope.RecoveryEnabled {
			t.Fatal("private authority checkpoint support was not bound to the world")
		}
		if mutatesWorld {
			source := scope.ResultSource()
			options.CommitEvents = func(ctx context.Context, batch netcode.RoomEvents) error {
				_, err := InTx(ctx, scope.Store, func(tx *sql.Tx) (struct{}, error) {
					active, err := source.SettleTx(ctx, tx, batch.Epoch, batch.Tick, false, func(saved worlds.Snapshot) (bool, error) {
						result, err := tx.ExecContext(ctx, `UPDATE world_states SET revision = revision + 1, state_data = '{"completed":true}'::jsonb
							WHERE id = $1 AND NOT (state_data ? 'completed')`, saved.ID)
						if err != nil {
							return false, err
						}
						changed, err := result.RowsAffected()
						return changed != 0, err
					})
					if err == nil && active != PersonalResultLive {
						err = roomdirectory.ErrUnavailable
					}
					return struct{}{}, err
				})
				f.commitErrors <- err
				return err
			}
		}
		return options, nil
	}
	child := Mode{Key: personalRecoveryChild, Parent: mode.Key, Name: "Linked room", PersonalWorld: true,
		PersonalAdmission: mode.PersonalAdmission, Options: mode.Options}
	child.Options.Recovery = nil
	key := rand.Text() + rand.Text()
	f.source, _, f.transport = lateRoomTestHost(t, ctx, f.store, key, mode, "", nil, child)
	f.replacement, _, _ = lateRoomTestHost(t, ctx, f.store, key, mode, "", nil, child)
	for i := range f.players {
		user, character := roomTestPlayer(t, ctx, f.store)
		f.players[i] = Identity{Account: user.Account, SessionID: user.SessionID}
		character.roomAccess = roomAccessFor(f.players[i])
		f.characters[i] = character
	}
	var err error
	f.view, err = f.source.create(ctx, f.players[0].ID, roomdirectory.CreateRoom{Name: "Recoverable expedition", Mode: mode.Key, Unlisted: true, Personal: true}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	allowEdit := false
	if _, err := f.store.changePersonalVisitor(ctx, f.view.WorldID, f.view.Owner, f.players[1].ID, &allowEdit); err != nil {
		t.Fatal(err)
	}
	for i, user := range f.players {
		character := f.characters[i]
		presence, err := f.store.beginPersonalVisit(ctx, f.view.WorldID, user, character.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		grants, err := f.source.reservePersonal(ctx, f.view.ID, []Character{character}, nil, &presence.personalReservation)
		if err != nil {
			t.Fatal(err)
		}
		if len(grants) != 1 || grants[0].AuthorityGeneration != f.source.directory.incarnation {
			t.Fatal("personal seat has no resumable authority generation")
		}
		f.transport.join(t, ctx, netcode.Connection(i+1), grants[0])
	}
	f.room, _ = f.source.localRoom(f.view.ID)
	data, err := f.room.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.source.directory.saveCheckpoint(ctx, data); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPostgresPersonalRoomCheckpointPreservesWorldAndSeat(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := preparePersonalRecoveryFixture(t, ctx, false, nil)
	child, err := f.source.linkedRoom(ctx, f.view, personalRecoveryChild)
	if err != nil {
		t.Fatal(err)
	}
	expireRecoveryHost(t, ctx, recoveryDirectoryFixture{store: f.store}, f.source)
	if _, err := f.replacement.activeWorld(ctx, f.view.Owner, f.view.CreateRoom); !errors.Is(err, errPersonalWorldRecovering) {
		t.Fatalf("world opening could escape a retained authority: %v", err)
	}
	seat := func(i int) (admission.SeatLocation, error) {
		return f.replacement.directory.seats().Locate(ctx, f.view.ID, f.characters[i].ID, f.players[i].ID, f.players[i].SessionID, checkpointLeaseLagSeconds)
	}
	if location, err := seat(1); err != nil || location.State != "recovering" || location.Node != nil {
		t.Fatalf("retained visitor seat lacked a private pending locator: %+v, %v", location, err)
	}
	if err := f.replacement.restoreExpiredRooms(ctx); err != nil {
		t.Fatal(err)
	}
	var oldChildExists bool
	if err := f.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM hosted_rooms WHERE id = $1)`, child.ID).Scan(&oldChildExists); err != nil || oldChildExists {
		t.Fatalf("recovery retained the old idle child authority: %v, %v", oldChildExists, err)
	}
	restored, found := f.replacement.localRoom(f.view.ID)
	if !found || restored.Epoch() != f.room.Epoch() {
		t.Fatal("replacement did not recreate the exact runtime")
	}
	opened, err := f.replacement.activeWorld(ctx, f.view.Owner, f.view.CreateRoom)
	if err != nil || opened.ID != f.view.ID || opened.WorldID != f.view.WorldID || opened.Node.ID != f.replacement.node.ID {
		t.Fatalf("personal world lost its original public identity: %+v, %v", opened, err)
	}
	for i := range f.players {
		location, err := seat(i)
		if err != nil || location.State != "ready" || location.Generation != f.replacement.directory.incarnation {
			t.Fatalf("seat did not remain on the restored room: %+v, %v", location, err)
		}
		var host, incarnation string
		if err := f.store.db.QueryRowContext(ctx, `SELECT host_id, host_incarnation FROM personal_world_memberships WHERE character_id = $1`,
			f.characters[i].ID).Scan(&host, &incarnation); err != nil || host != f.replacement.node.ID || incarnation != location.Generation {
			t.Fatalf("personal membership did not follow its authority: %q, %q, %v", host, incarnation, err)
		}
	}
	if _, err := f.store.cancelPersonalPresence(ctx, f.view.WorldID, f.characters[1].ID, f.players[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := seat(1); !errors.Is(err, admission.ErrNotFound) {
		t.Fatalf("cancelled visit retained the restored seat locator: %v", err)
	}
	if allowed, err := f.replacement.directory.recoveryResumeAllowed(ctx, f.view.ID, f.characters[1].ID); err != nil || allowed {
		t.Fatalf("cancelled visit retained the restored resume right: %v, %v", allowed, err)
	}
}

func TestPostgresPersonalRoomCloseRetainsPublishedResultAuthority(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var pending []netcode.Tick
	f := preparePersonalRecoveryFixture(t, ctx, false, func(string) (bool, []netcode.Tick) { return true, pending })
	source := PersonalRoom{Store: f.store, WorldID: f.view.WorldID, RoomID: f.view.ID, Mode: f.view.Mode,
		RecoveryEnabled: true, rooms: f.source}.ResultSource()
	epoch := f.room.Epoch()
	oldTick, _ := f.room.State()
	pending = []netcode.Tick{oldTick, oldTick + 1}
	// The oldest write committed, but its local journal has not yet ACKed.
	if _, err := InTx(ctx, f.store, func(tx *sql.Tx) (struct{}, error) {
		_, err := source.SettleTx(ctx, tx, epoch, oldTick, true, rejectRoomResult)
		return struct{}{}, err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.source.Close(ctx, f.view.ID, f.view.Owner, false); err != nil {
		t.Fatal(err)
	}
	through, _ := f.room.State()
	if through == 0 {
		t.Fatal("no finished ticks to retain")
	}
	if err := f.source.ReleaseHost(ctx); err != nil {
		t.Fatal(err)
	}
	assertAuthority := func(source PersonalResultSource, epoch uint64, tick netcode.Tick, want PersonalResultAuthority) {
		t.Helper()
		found, err := InTx(ctx, f.store, func(tx *sql.Tx) (PersonalResultAuthority, error) {
			return source.SettleTx(ctx, tx, epoch, tick, false, rejectRoomResult)
		})
		if err != nil || found != want {
			t.Fatalf("result authority for epoch %d tick %d = %v, want %v (%v)", epoch, tick, found, want, err)
		}
	}
	assertAuthority(source, epoch, through, PersonalResultRetired)
	assertAuthority(source, epoch, through+1, PersonalResultFenced)
	assertAuthority(source, epoch^1, through, PersonalResultFenced)
	other := source
	other.Incarnation = rand.Text()
	assertAuthority(other, epoch, through, PersonalResultFenced)
	if _, err := f.replacement.create(ctx, f.view.Owner, f.view.CreateRoom, "", false); !errors.Is(err, errPersonalWorldRecovering) {
		t.Fatalf("replacement opened before the prior critical effect settled: %v", err)
	}
	if _, err := InTx(ctx, f.store, func(tx *sql.Tx) (struct{}, error) {
		_, err := source.SettleTx(ctx, tx, epoch, oldTick+1, true, rejectRoomResult)
		return struct{}{}, err
	}); err != nil {
		t.Fatal(err)
	}
	if next, err := f.replacement.create(ctx, f.view.Owner, f.view.CreateRoom, "", false); err != nil || next.WorldID != f.view.WorldID {
		t.Fatalf("same world did not reopen after the previous result finished: %v", err)
	}
}

func TestPostgresPersonalRoomReopensWithoutTheOldResultJournal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var pending []netcode.Tick
	f := preparePersonalRecoveryFixture(t, ctx, false, func(string) (bool, []netcode.Tick) { return true, pending })
	source := PersonalRoom{WorldID: f.view.WorldID, RoomID: f.view.ID, Mode: f.view.Mode,
		RecoveryEnabled: true, rooms: f.source}.ResultSource()
	committed, _ := f.room.State()
	abandoned := committed + 1
	pending = []netcode.Tick{committed, abandoned}
	owner := f.players[0]
	character := f.characters[0]
	if err := f.store.ApplyRoomReward(ctx, RoomReward{ID: rand.Text(), Source: "recovery-test", Mode: f.view.Mode,
		Room: f.view.ID, Epoch: f.room.Epoch(), Tick: uint64(committed), OccurredAt: time.Now(),
		Characters: []string{character.ID}, Item: ItemStack{Key: "already-awarded", Quantity: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := InTx(ctx, f.store, func(tx *sql.Tx) (struct{}, error) {
		_, err := source.SettleTx(ctx, tx, f.room.Epoch(), committed, true, func(saved worlds.Snapshot) (bool, error) {
			_, err := tx.ExecContext(ctx, `UPDATE world_states SET revision = revision + 1,
				state_data = '{"door_open":true}'::jsonb WHERE id = $1`, saved.ID)
			return err == nil, err
		})
		return struct{}{}, err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.source.Close(ctx, f.view.ID, owner.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := f.source.ReleaseHost(ctx); err != nil {
		t.Fatal(err)
	}
	world, err := f.store.personalWorld(ctx, source.World, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	reopen := func() (admission.Grant, error) {
		return f.replacement.joinPersonalWorld(ctx, world, owner, character, source.Room, "", nil, false)
	}
	if _, err := reopen(); !errors.Is(err, errPersonalWorldRecovering) {
		t.Fatalf("old journal lost its retry interval: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE room_result_retirements SET retry_until = clock_timestamp()
		WHERE room_id = $1`, source.Room); err != nil {
		t.Fatal(err)
	}
	grant, err := reopen()
	if err != nil || grant.Room.ID == source.Room || grant.Room.WorldID != source.World {
		t.Fatalf("database-only safe reentry did not return the same world with a new room: %+v, %v", grant, err)
	}
	if replay, err := reopen(); err != nil || replay.Room.ID != grant.Room.ID || replay.Ticket != grant.Ticket {
		t.Fatalf("retry of safe reentry did not retain the new reservation: %+v, %v", replay, err)
	}
	var abandonedAt time.Time
	var doorOpen, archived, alreadyCommitted bool
	if err := f.store.db.QueryRowContext(ctx, `SELECT (w.state_data ->> 'door_open')::boolean, r.abandoned_at,
		r.abandoned_ordered_ticks = ARRAY[$2::bigint] AND cardinality(r.pending_ordered_ticks) = 0,
		EXISTS (SELECT 1 FROM room_ordered_result_receipts o WHERE o.room_id = r.room_id AND o.tick = $3)
		FROM room_result_retirements r JOIN world_states w ON w.id = r.world_id WHERE r.room_id = $1`,
		source.Room, abandoned, committed).Scan(&doorOpen, &abandonedAt, &archived, &alreadyCommitted); err != nil ||
		!doorOpen || !archived || abandonedAt.IsZero() || !alreadyCommitted {
		t.Fatalf("reentry lost committed progress or failed to archive the abandoned effect: %v, %v, %v, %v, %v",
			doorOpen, abandonedAt, archived, alreadyCommitted, err)
	}
	inventory, err := f.store.Inventory(ctx, owner.ID, character.ID)
	if err != nil || len(inventory.Items) != 1 || inventory.Items[0] != (ItemStack{Key: "already-awarded", Quantity: 1}) {
		t.Fatalf("reentry changed a committed reward: %+v, %v", inventory.Items, err)
	}
	authority, err := InTx(ctx, f.store, func(tx *sql.Tx) (PersonalResultAuthority, error) {
		return source.SettleTx(ctx, tx, f.room.Epoch(), abandoned, false, rejectRoomResult)
	})
	if err != nil || authority != PersonalResultFenced {
		t.Fatalf("a recovered old disk could still publish the abandoned battle: %v, %v", authority, err)
	}
}

func TestPostgresPersonalLocalRetirementReleasesOnOrderedCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	f := preparePersonalRecoveryFixture(t, ctx, false, nil)
	source := PersonalResultSource{World: f.view.WorldID, Room: rand.Text(), Mode: f.view.Mode, Host: "local"}
	const resultTick = netcode.Tick(2)
	if err := f.store.retireLocalResults(ctx, source, 1, 2, []netcode.Tick{resultTick}); err != nil {
		t.Fatal(err)
	}
	if err := waitForRetiredResults(ctx, f.store.db, source.World, source.Mode); !errors.Is(err, errPersonalWorldRecovering) {
		t.Fatalf("local reopen was not fenced: %v", err)
	}
	if _, err := InTx(ctx, f.store, func(tx *sql.Tx) (struct{}, error) {
		_, err := source.SettleTx(ctx, tx, 1, resultTick, true, rejectRoomResult)
		return struct{}{}, err
	}); err != nil {
		t.Fatal(err)
	}
	if err := waitForRetiredResults(ctx, f.store.db, source.World, source.Mode); err != nil {
		t.Fatalf("local reopen remained fenced after the committed result: %v", err)
	}
	source.Room = rand.Text()
	if err := f.store.retireLocalResults(ctx, source, 1, 2, []netcode.Tick{resultTick}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE room_result_retirements SET retry_until = clock_timestamp()
		WHERE room_id = $1`, source.Room); err != nil {
		t.Fatal(err)
	}
	if _, err := InTx(ctx, f.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, resolveRetiredResults(ctx, tx, source.World, source.Mode)
	}); err != nil {
		t.Fatalf("local reopen could not abandon an expired journal intent: %v", err)
	}
	if authority, err := InTx(ctx, f.store, func(tx *sql.Tx) (PersonalResultAuthority, error) {
		return source.SettleTx(ctx, tx, 1, resultTick, false, rejectRoomResult)
	}); err != nil || authority != PersonalResultFenced {
		t.Fatalf("late local replay escaped the abandoned tick fence: %v, %v", authority, err)
	}
}

func TestPostgresPersonalRoomCheckpointRejectsPartialRoomFamily(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := preparePersonalRecoveryFixture(t, ctx, false, nil)
	child, err := f.source.linkedRoom(ctx, f.view, personalRecoveryChild)
	if err != nil {
		t.Fatal(err)
	}
	guest, character := f.players[1], f.characters[1]
	intent := admission.Passage{Authority: f.source.directory.seatAuthority(), Account: guest.ID, Session: guest.SessionID,
		Character: character.ID, Request: "enter-linked-room", Portal: "gate", Source: f.view.ID, SourceEpoch: "0000000000000001",
		WorldID: f.view.WorldID, SourceActor: 7, Target: child.ID, TargetEpoch: "0000000000000002",
		ReservationEnd: time.Now().Add(20 * time.Second).Truncate(time.Microsecond)}
	seats := f.source.directory.seats()
	if err := seats.PreparePassage(ctx, intent); err != nil {
		t.Fatal(err)
	}
	image, err := f.room.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.source.directory.saveCheckpoint(ctx, image); !errors.Is(err, ErrConflict) {
		t.Fatalf("captured a partial image while a passage was pending: %v", err)
	}
	intent.SourceCheckpointTick = nextSeatCheckpointTick(f.room)
	if err := seats.CommitPassage(ctx, intent); err != nil {
		t.Fatal(err)
	}
	expireRecoveryHost(t, ctx, recoveryDirectoryFixture{store: f.store}, f.source)
	if _, err := f.replacement.directory.loadRecoveryCandidate(ctx, f.view.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replacement loaded only the root with a player still in a child: %v", err)
	}
	reopened, err := f.replacement.create(ctx, f.view.Owner, f.view.CreateRoom, "", false)
	if err != nil || reopened.ID == f.view.ID || reopened.WorldID != f.view.WorldID {
		t.Fatalf("safe reopen could not retain the durable world: %+v, %v", reopened, err)
	}
}

func TestPostgresPersonalRoomCheckpointCannotRestoreReleasedCredentialAfterReseat(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := preparePersonalRecoveryFixture(t, ctx, false, nil)
	guest, character := f.players[1], f.characters[1]
	if err := f.source.Leave(ctx, f.view.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	visit, err := f.store.beginPersonalVisit(ctx, f.view.WorldID, guest, character.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	grants, err := f.source.reservePersonal(ctx, f.view.ID, []Character{character}, nil, &visit.personalReservation)
	if err != nil {
		t.Fatal(err)
	}
	f.transport.join(t, ctx, 3, grants[0])
	expireRecoveryHost(t, ctx, recoveryDirectoryFixture{store: f.store}, f.source)
	if _, err := f.replacement.directory.loadRecoveryCandidate(ctx, f.view.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a replacement credential made the earlier image eligible: %v", err)
	}
}

func TestPostgresPersonalRoomCheckpointExcludesHistoryBeforeDurableResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := preparePersonalRecoveryFixture(t, ctx, true, nil)
	tick, _ := f.room.State()
	packet, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: f.room.Epoch(), Sequence: 1, Kind: 1, IssuedTick: uint64(tick),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	f.transport.input <- netcode.TransportEvent{Connection: 1, Kind: netcode.Message, Data: packet}
	select {
	case err := <-f.commitErrors:
		if err != nil {
			t.Fatalf("world result could not commit with its checkpoint fence: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var revision, minimum, prior uint64
	if err := f.store.db.QueryRowContext(ctx, `SELECT w.revision, r.checkpoint_min_tick, cp.tick FROM hosted_rooms r
		JOIN hosted_room_checkpoints cp ON cp.room_id = r.id JOIN world_states w ON w.id = r.world_id WHERE r.id = $1`, f.view.ID).
		Scan(&revision, &minimum, &prior); err != nil || revision != 2 || minimum <= prior {
		t.Fatalf("checkpoint floor was not advanced in the result transaction: revision=%d floor=%d previous=%d, %v", revision, minimum, prior, err)
	}
	expireRecoveryHost(t, ctx, recoveryDirectoryFixture{store: f.store}, f.source)
	if _, err := f.replacement.directory.loadRecoveryCandidate(ctx, f.view.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replacement loaded an image from before the durable result: %v", err)
	}
	if _, err := f.replacement.directory.seats().Locate(ctx, f.view.ID, f.characters[0].ID, f.players[0].ID,
		f.players[0].SessionID, checkpointLeaseLagSeconds); !errors.Is(err, admission.ErrNotFound) {
		t.Fatalf("seat locator advertised a stale world image: %v", err)
	}
	reopened, err := f.replacement.create(ctx, f.view.Owner, f.view.CreateRoom, "", false)
	if err != nil || reopened.ID == f.view.ID || reopened.WorldID != f.view.WorldID {
		t.Fatalf("safe reopen could not retain the durable world: %+v, %v", reopened, err)
	}
}

func rejectRoomResult(worlds.Snapshot) (bool, error) { return false, nil }

func TestPostgresPersonalSettlementRollsBackWithItsOrderedReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	f := preparePersonalRecoveryFixture(t, ctx, false, nil)
	source := PersonalRoom{WorldID: f.view.WorldID, RoomID: f.view.ID, Mode: f.view.Mode,
		RecoveryEnabled: true, rooms: f.source}.ResultSource()
	const tick = netcode.Tick(42)
	apply := func() error {
		_, err := InTx(ctx, f.store, func(tx *sql.Tx) (PersonalResultAuthority, error) {
			return source.SettleTx(ctx, tx, f.room.Epoch(), tick, true, func(saved worlds.Snapshot) (bool, error) {
				_, err := worlds.SaveTx(ctx, tx, saved, []byte(`{"settled":true}`))
				return err == nil, err
			})
		})
		return err
	}
	check := func(wantApplied bool, wantFence netcode.Tick, wantReceipts int) {
		t.Helper()
		var applied bool
		var fence netcode.Tick
		var receipts int
		err := f.store.db.QueryRowContext(ctx, `SELECT w.state_data ? 'settled', r.checkpoint_min_tick,
			(SELECT count(*) FROM room_ordered_result_receipts o WHERE o.room_id=r.id)
			FROM hosted_rooms r JOIN world_states w ON w.id = r.world_id WHERE r.id=$1`, source.Room).Scan(&applied, &fence, &receipts)
		if err != nil || applied != wantApplied || fence != wantFence || receipts != wantReceipts {
			t.Fatalf("settlement diverged: world=%t fence=%d receipts=%d (%v)", applied, fence, receipts, err)
		}
	}
	check(false, 0, 0)
	func() {
		if _, err := f.store.db.ExecContext(ctx, `ALTER TABLE room_ordered_result_receipts ADD CONSTRAINT reject_result_tick
			CHECK (tick <> 42) NOT VALID`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, err := f.store.db.ExecContext(cleanup, `ALTER TABLE room_ordered_result_receipts DROP CONSTRAINT reject_result_tick`); err != nil {
				t.Error(err)
			}
		}()
		if err := apply(); SQLState(err) != "23514" {
			t.Fatalf("expected an ordered receipt failure: %v", err)
		}
		check(false, 0, 0)
	}()
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	check(true, tick, 1)
	if _, err := InTx(ctx, f.store, func(tx *sql.Tx) (PersonalResultAuthority, error) {
		return source.SettleTx(ctx, tx, f.room.Epoch(), tick+1, true, rejectRoomResult)
	}); err != nil {
		t.Fatal(err)
	}
	check(true, tick, 2)
}
