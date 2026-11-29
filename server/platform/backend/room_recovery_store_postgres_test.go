package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type recoveryTestWorld struct {
	idleWorld
	Actors []netcode.ActorState
}

func (w *recoveryTestWorld) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{Actors: w.Actors}, nil
}

func (w *recoveryTestWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	w.Actors = make([]netcode.ActorState, len(input.Players))
	for index, player := range input.Players {
		w.Actors[index] = netcode.ActorState{ID: player.Actor, X: int32(input.Tick)}
	}
	frame := netcode.Frame{Actors: w.Actors, CommandApplied: make([]bool, len(input.Commands))}
	for index, command := range input.Commands {
		frame.CommandApplied[index] = command.Kind == 1
	}
	return frame, nil
}

func (w *recoveryTestWorld) SaveReplayState() ([]byte, error) { return json.Marshal(w.Actors) }
func (w *recoveryTestWorld) RestoreReplayState(data []byte) error {
	return json.Unmarshal(data, &w.Actors)
}

type recoveryDirectoryFixture struct {
	store            *Store
	old, left, right *Rooms
	room, standby    RoomView
	requestKey       string
	players          [2]Session
	characters       [2]Character
	checkpoint       []byte
	options          netcode.RoomOptions
	wires            map[*Rooms]*lateRoomWire
}

func prepareRecoveryDirectory(t *testing.T, ctx context.Context) recoveryDirectoryFixture {
	t.Helper()
	store := testPostgresStore(t)
	mode := Mode{Key: "recovery", Options: netcode.RoomOptions{Ruleset: "recovery/v1", Config: netcode.DefaultRoomConfig(),
		Recovery: &netcode.RoomRecovery{}, NewWorld: func([]byte) (netcode.World, error) { return &recoveryTestWorld{}, nil }}}
	key := rand.Text() + rand.Text()
	old, _, wire := lateRoomTestHost(t, ctx, store, key, mode, "", nil)
	left, _, leftWire := lateRoomTestHost(t, ctx, store, key, mode, "", nil)
	right, _, rightWire := lateRoomTestHost(t, ctx, store, key, mode, "", nil)
	f := recoveryDirectoryFixture{store: store, old: old, left: left, right: right, requestKey: rand.Text(), options: mode.Options,
		wires: map[*Rooms]*lateRoomWire{left: leftWire, right: rightWire}}
	for index := range f.players {
		player, character := roomTestPlayer(t, ctx, store)
		character.roomAccess = &roomAccessRef{Session: player.SessionID}
		f.players[index], f.characters[index] = player, character
	}
	var err error
	f.room, err = old.create(ctx, f.players[0].ID, CreateRoom{Name: "Authority", Mode: mode.Key}, f.requestKey, false)
	if err != nil {
		t.Fatal(err)
	}
	f.standby, err = left.create(ctx, f.players[1].ID, CreateRoom{Name: "Standby", Mode: mode.Key}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := old.Reserve(ctx, f.room.ID, f.characters[:])
	if err != nil {
		t.Fatal(err)
	}
	for index, grant := range grants {
		wire.join(t, ctx, netcode.Connection(index+1), grant)
	}
	room, found := old.localRoom(f.room.ID)
	if !found {
		t.Fatal("source runtime was not registered")
	}
	f.checkpoint, err = room.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.directory.saveCheckpoint(ctx, f.checkpoint); err != nil {
		t.Fatal(err)
	}
	return f
}

func expireRecoveryHost(t *testing.T, ctx context.Context, f recoveryDirectoryFixture, rooms *Rooms) {
	t.Helper()
	if err := rooms.network.Close(); err != nil {
		t.Fatal(err)
	}
	// Advance eligibility at the existing PostgreSQL lease boundary. The local
	// runtime is already stopped, as it would be after the owning process died.
	if _, err := f.store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, rooms.node.ID); err != nil {
		t.Fatal(err)
	}
	if err := rooms.directory.renew(ctx); !errors.Is(err, errHostUnavailable) {
		t.Fatalf("previous instance retained authority: %v", err)
	}
}

func (f recoveryDirectoryFixture) reconstruct(host *Rooms, publish func(*netcode.Room) error) (*netcode.Room, error) {
	options := f.options
	options.Recovery = &netcode.RoomRecovery{Checkpoint: f.checkpoint, Publish: publish}
	return host.network.AddRoom(f.room.ID, options)
}

func assertPendingResume(t *testing.T, ctx context.Context, transport *lateRoomWire, room string) {
	t.Helper()
	const testLink = 20
	payload, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
		Version: netcode.ProtocolVersion, Room: room, ResumeToken: make([]byte, 32),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	transport.input <- netcode.TransportEvent{Connection: testLink, Kind: netcode.Connected}
	transport.input <- netcode.TransportEvent{Connection: testLink, Kind: netcode.Message, Data: payload}
	select {
	case reply := <-transport.output:
		if reply.connection != testLink || reply.packet.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_OVERLOADED {
			t.Fatalf("staged runtime failed to gate resume: %v", reply.packet)
		}
	case <-ctx.Done():
		t.Fatal("pending UDP resume received no reply")
	}
}

func TestPostgresRoomCheckpointTransfersOnlyOneExactAuthority(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	f := prepareRecoveryDirectory(t, ctx)
	if err := f.old.directory.saveCheckpoint(ctx, f.checkpoint); err != nil {
		t.Fatalf("identical checkpoint retry failed: %v", err)
	}
	if _, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read live source as expired recovery candidate: %v", err)
	}
	expireRecoveryHost(t, ctx, f, f.old)
	if err := f.left.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.old.directory.saveCheckpoint(ctx, f.checkpoint); !errors.Is(err, errHostUnavailable) {
		t.Fatalf("expired source could still write images: %v", err)
	}
	if err := f.old.directory.remove(ctx, f.room.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.old.directory.releaseSeat(ctx, f.room.ID, f.characters[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := f.left.directory.claim(ctx, f.standby.ID, []Character{f.characters[0]}); !errors.Is(err, ErrConflict) {
		t.Fatalf("retained room lost its unique character placement: %v", err)
	}
	if err := f.left.directory.publish(ctx, RoomView{ID: rand.Text(), Owner: f.room.Owner, Node: f.left.node,
		CreateRoom: f.room.CreateRoom}, f.requestKey, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("original create key displaced the retained room: %v", err)
	}
	var oldIncarnation string
	if err := f.store.db.QueryRowContext(ctx, `SELECT incarnation FROM room_hosts WHERE id = $1`, f.old.node.ID).Scan(&oldIncarnation); err != nil {
		t.Fatal(err)
	}
	candidate, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID)
	if err != nil || !bytes.Equal(candidate.data, f.checkpoint) || candidate.incarnation != oldIncarnation {
		t.Fatalf("wrong expired authority checkpoint: %v", err)
	}
	stale := candidate
	stale.incarnation = rand.Text()
	if _, err := f.left.directory.claimRecovery(ctx, stale, rand.Text()); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale source generation could claim the room: %v", err)
	}

	type claimAttempt struct {
		host  *Rooms
		claim roomRecoveryClaim
		err   error
	}
	results := make(chan claimAttempt, 2)
	for _, host := range []*Rooms{f.left, f.right} {
		go func() {
			claimed, err := host.directory.claimRecovery(ctx, candidate, rand.Text())
			results <- claimAttempt{host, claimed, err}
		}()
	}
	var winner claimAttempt
	for range 2 {
		attempt := <-results
		if attempt.err == nil && winner.host == nil {
			winner = attempt
		} else if !errors.Is(attempt.err, ErrConflict) && !errors.Is(attempt.err, errHostUnavailable) {
			t.Fatalf("unexpected competing claim result: %v", attempt.err)
		}
	}
	if winner.host == nil {
		t.Fatal("no replacement acquired authority")
	}
	if replay, err := winner.host.directory.claimRecovery(ctx, candidate, winner.claim.token); err != nil || replay != winner.claim {
		t.Fatalf("retry lost the original claim: %v, %v", replay, err)
	}
	if _, err := f.left.directory.room(ctx, f.room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("staged room was visible before its runtime was ready: %v", err)
	}
	if err := f.left.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	room, err := f.reconstruct(winner.host, func(room *netcode.Room) error {
		assertPendingResume(t, ctx, f.wires[winner.host], f.room.ID)
		wrong := winner.claim
		wrong.token = rand.Text()
		if err := winner.host.directory.completeRecovery(ctx, wrong, room); !errors.Is(err, errHostUnavailable) {
			t.Fatalf("wrong receipt published the staged room: %v", err)
		}
		return winner.host.directory.completeRecovery(ctx, winner.claim, room)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := winner.host.directory.completeRecovery(ctx, winner.claim, room); err != nil {
		t.Fatalf("completion retry differed: %v", err)
	}
	ready := f.room
	ready.Node = winner.host.node
	ready = winner.host.withOccupancy(ready, room)
	visible, err := f.old.directory.room(ctx, f.room.ID)
	if err != nil || !reflect.DeepEqual(visible, ready) {
		t.Fatalf("wrong reactivated endpoint: %+v / %+v (%v)", visible, ready, err)
	}
	for _, character := range f.characters {
		if held, err := f.left.directory.hasSeat(ctx, f.room.ID, character.ID); !held || err != nil {
			t.Fatalf("transfer did not preserve %s placement: %v %v", character.ID, held, err)
		}
	}
}

func TestPostgresRoomCheckpointReassignsFailedStagingAndRefusesRevokedSeat(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	f := prepareRecoveryDirectory(t, ctx)
	// Graceful release also keeps the approved image while dropping the lease.
	if err := f.old.network.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.old.ReleaseHost(ctx); err != nil {
		t.Fatal(err)
	}
	candidate, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldClaim, err := f.left.directory.claimRecovery(ctx, candidate, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	expireRecoveryHost(t, ctx, f, f.left)
	candidate, err = f.right.directory.loadRecoveryCandidate(ctx, f.room.ID)
	if err != nil || candidate.source != f.left.node.ID || !slices.Equal(candidate.data, f.checkpoint) {
		t.Fatalf("replacement of an unfinished claim lost the checkpoint: %v", err)
	}
	claim, err := f.right.directory.claimRecovery(ctx, candidate, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE auth_sessions SET room_access_revoked = TRUE WHERE id = $1`, f.players[1].SessionID); err != nil {
		t.Fatal(err)
	}
	_, err = f.reconstruct(f.right, func(room *netcode.Room) error {
		if err := f.left.directory.completeRecovery(ctx, oldClaim, room); err == nil {
			t.Fatal("old staged authority completed after another host took over")
		}
		return f.right.directory.completeRecovery(ctx, claim, room)
	})
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked seat was restored: %v", err)
	}
	if _, found := f.right.network.Room(f.room.ID); found {
		t.Fatal("failed authorization started a UDP runtime")
	}
	if _, err := f.right.directory.room(ctx, f.room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed recovered room was published: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE hosted_room_checkpoints SET recover_until = clock_timestamp() WHERE room_id = $1`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	expireRecoveryHost(t, ctx, f, f.right)
	// A new directory sweeper can remove terminal retention with no stray seats.
	replacement := newDirectoryTestHost(t, rand.Text())
	if err := replacement.EnableCluster(ctx, f.store, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replacement.ReleaseHost(context.Background()) })
	if err := replacement.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	var seats int
	if err := f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM hosted_seats WHERE room_id = $1`, f.room.ID).Scan(&seats); err != nil || seats != 0 {
		t.Fatalf("expired recovery retained %d seats: %v", seats, err)
	}
}
