package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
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
		if frame.CommandApplied[index] {
			frame.Events = append(frame.Events, netcode.WorldEvent{Kind: 1, Source: command.Actor})
		}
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
	room, standby    roomdirectory.RoomView
	requestKey       string
	players          [2]Session
	characters       [2]Character
	checkpoint       []byte
	options          netcode.RoomOptions
	wires            map[*Rooms]*lateRoomWire
}

func prepareRecoveryDirectory(t *testing.T, ctx context.Context, commit func(context.Context, *Store, netcode.RoomEvents) error,
	policy ...netcode.ReconnectRetention) recoveryDirectoryFixture {
	t.Helper()
	store := testPostgresStore(t)
	mode := Mode{Key: "recovery", Options: netcode.RoomOptions{Ruleset: "recovery/v1", Config: netcode.DefaultRoomConfig(),
		Recovery: &netcode.RoomRecovery{}, NewWorld: func([]byte) (netcode.World, error) { return &recoveryTestWorld{}, nil }}}
	if len(policy) == 1 {
		mode.ReconnectRetention = func(Character) netcode.ReconnectRetention { return policy[0] }
	}
	if commit != nil {
		mode.Options.CommitEvents = func(ctx context.Context, batch netcode.RoomEvents) error { return commit(ctx, store, batch) }
	}
	key := rand.Text() + rand.Text()
	old, _, wire := lateRoomTestHost(t, ctx, store, key, mode, "", nil)
	left, _, leftWire := lateRoomTestHost(t, ctx, store, key, mode, "", nil)
	right, _, rightWire := lateRoomTestHost(t, ctx, store, key, mode, "", nil)
	for _, host := range []*Rooms{old, left, right} {
		setRecoveryTestFingerprint(t, ctx, host, strings.Repeat("a", 64))
	}
	f := recoveryDirectoryFixture{store: store, old: old, left: left, right: right, requestKey: rand.Text(), options: mode.Options,
		wires: map[*Rooms]*lateRoomWire{old: wire, left: leftWire, right: rightWire}}
	for index := range f.players {
		player, character := roomTestPlayer(t, ctx, store)
		character.roomAccess = &admission.AccessRef{Session: player.SessionID}
		f.players[index], f.characters[index] = player, character
	}
	var err error
	f.room, err = old.create(ctx, f.players[0].ID, roomdirectory.CreateRoom{Name: "Authority", Mode: mode.Key}, f.requestKey, false)
	if err != nil {
		t.Fatal(err)
	}
	f.standby, err = left.create(ctx, f.players[1].ID, roomdirectory.CreateRoom{Name: "Standby", Mode: mode.Key}, "", false)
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

func setRecoveryTestFingerprint(t *testing.T, ctx context.Context, host *Rooms, fingerprint string) {
	t.Helper()
	if _, err := host.directory.store.db.ExecContext(ctx, `UPDATE room_hosts SET mode_fingerprints = jsonb_build_object('recovery', $1::text)
		WHERE id = $2`, fingerprint, host.node.ID); err != nil {
		t.Fatal(err)
	}
	host.directory.modeFingerprints["recovery"] = fingerprint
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
	if err := rooms.directory.renew(ctx); !errors.Is(err, roomdirectory.ErrUnavailable) {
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
	f := prepareRecoveryDirectory(t, ctx, nil)
	if err := f.old.directory.saveCheckpoint(ctx, f.checkpoint); err != nil {
		t.Fatalf("identical checkpoint retry failed: %v", err)
	}
	if _, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read live source as expired recovery candidate: %v", err)
	}
	if err := f.old.refreshOccupancy(ctx); err != nil {
		t.Fatal(err)
	}
	assertDirectoryAuthority(t, ctx, f, f.old)
	expireRecoveryHost(t, ctx, f, f.old)
	assertDirectoryAuthority(t, ctx, f, nil)
	if err := f.left.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.old.directory.saveCheckpoint(ctx, f.checkpoint); !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("expired source could still write images: %v", err)
	}
	if err := f.old.directory.remove(ctx, f.room.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.old.directory.seats().Release(ctx, f.old.directory.incarnation, f.room.ID, f.characters[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := f.left.directory.seats().Claim(ctx, f.left.directory.seatAuthority(), f.standby.ID, admissionMembers([]Character{f.characters[0]})); !errors.Is(err, admission.ErrConflict) {
		t.Fatalf("retained room lost its unique character placement: %v", err)
	}
	if err := f.left.directory.publish(ctx, roomdirectory.RoomView{ID: rand.Text(), Owner: f.room.Owner, Node: f.left.node,
		CreateRoom: f.room.CreateRoom}, f.requestKey, "", false); !errors.Is(err, ErrConflict) {
		t.Fatalf("original create key displaced the retained room: %v", err)
	}
	var oldIncarnation string
	if err := f.store.db.QueryRowContext(ctx, `SELECT incarnation FROM room_hosts WHERE id = $1`, f.old.node.ID).Scan(&oldIncarnation); err != nil {
		t.Fatal(err)
	}
	candidate, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID)
	if err != nil || !bytes.Equal(candidate.Data, f.checkpoint) || candidate.Incarnation != oldIncarnation {
		t.Fatalf("wrong expired authority checkpoint: %v", err)
	}
	stale := candidate
	stale.Incarnation = rand.Text()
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
		} else if !errors.Is(attempt.err, ErrConflict) && !errors.Is(attempt.err, roomdirectory.ErrUnavailable) {
			t.Fatalf("unexpected competing claim result: %v", attempt.err)
		}
	}
	if winner.host == nil {
		t.Fatal("no replacement acquired authority")
	}
	if replay, err := winner.host.directory.claimRecovery(ctx, candidate, winner.claim.Token); err != nil || replay != winner.claim {
		t.Fatalf("retry lost the original claim: %v, %v", replay, err)
	}
	assertDirectoryAuthority(t, ctx, f, nil)
	if allowed, err := winner.host.directory.recoveryResumeAllowed(ctx, f.room.ID, f.characters[0].ID); err != nil || allowed {
		t.Fatalf("the staged host accepted a resumed seat: %v %v", allowed, err)
	}
	if err := f.left.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	room, err := f.reconstruct(winner.host, func(room *netcode.Room) error {
		assertPendingResume(t, ctx, f.wires[winner.host], f.room.ID)
		wrong := winner.claim
		wrong.Token = rand.Text()
		if err := winner.host.directory.completeRecovery(ctx, wrong, room); !errors.Is(err, roomdirectory.ErrUnavailable) {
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
	assertDirectoryAuthority(t, ctx, f, winner.host)
	for _, character := range f.characters {
		if held, err := f.left.directory.seats().Contains(ctx, f.room.ID, character.ID); !held || err != nil {
			t.Fatalf("transfer did not preserve %s placement: %v %v", character.ID, held, err)
		}
	}
	resumes := func(host *Rooms, seat int, want bool) {
		t.Helper()
		if allowed, err := host.directory.recoveryResumeAllowed(ctx, f.room.ID, f.characters[seat].ID); err != nil || allowed != want {
			t.Fatalf("host %s resume for seat %d = %v / %v, want %v", host.node.ID, seat, allowed, err, want)
		}
	}
	resumes(winner.host, 0, true)
	resumes(f.old, 0, false)
	if _, err := f.store.db.ExecContext(ctx, `UPDATE auth_sessions SET room_access_revoked = TRUE WHERE id = $1`, f.players[0].SessionID); err != nil {
		t.Fatal(err)
	}
	resumes(winner.host, 0, false)
	resumes(winner.host, 1, true)
}

// All three projections use the same authority fence, including during a
// staged transfer to a target with a valid host lease.
func assertDirectoryAuthority(t *testing.T, ctx context.Context, f recoveryDirectoryFixture, host *Rooms) {
	t.Helper()
	repo := f.left.directory.projection()
	exact, exactErr := repo.Get(ctx, f.room.ID)
	listed, listErr := repo.Lookup(ctx, f.players[1].ID, []string{f.room.ID})
	page, pageErr := f.right.SearchClusterRooms(ctx, roomdirectory.RoomDirectoryQuery{ID: f.room.ID})
	if listErr != nil || pageErr != nil {
		t.Fatalf("snapshot read error: public=%v operator=%v", listErr, pageErr)
	}
	public, found := listed[f.room.ID]
	if host == nil {
		if !errors.Is(exactErr, roomdirectory.ErrNotFound) || found || len(page.Rooms) != 0 {
			t.Fatalf("inactive authority visible: exact=%+v %v public=%+v operator=%+v", exact, exactErr, public, page)
		}
		return
	}
	if exactErr != nil || exact.ID != f.room.ID || exact.Node.ID != host.node.ID ||
		!found || public.Node.ID != host.node.ID || len(page.Rooms) != 1 ||
		page.Rooms[0].Node.ID != host.node.ID || !page.Rooms[0].Listed {
		t.Fatalf("expected room %s on %s: exact=%+v %v public=%+v operator=%+v", f.room.ID, host.node.ID, exact, exactErr, public, page)
	}
}

func TestPostgresRoomCheckpointReassignsFailedStagingAndRefusesRevokedSeat(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	f := prepareRecoveryDirectory(t, ctx, nil)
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
	if err != nil || candidate.Source != f.left.node.ID || !slices.Equal(candidate.Data, f.checkpoint) {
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
	if err := publishTestCluster(ctx, replacement, f.store, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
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

func TestPostgresRoomCheckpointAndResultShareCommit(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	results := make(chan RoomReward, 2)
	f := prepareRecoveryDirectory(t, ctx, func(ctx context.Context, store *Store, batch netcode.RoomEvents) error {
		result := RoomReward{ID: fmt.Sprintf("%s.%016x.%d", batch.Room, batch.Epoch, batch.Tick), Room: batch.Room, Epoch: batch.Epoch,
			Tick: uint64(batch.Tick), Mode: "recovery", Source: "battle", OccurredAt: batch.OccurredAt,
			Gold: 9, NotificationKind: "battle_reward"}
		for _, member := range batch.Members {
			if member.Actor != 0 {
				result.Characters = append(result.Characters, member.Principal)
			}
		}
		err := NewRewardQueue(store, time.Second).SubmitRoomResult(ctx, result, batch)
		results <- result
		return err
	})
	room, _ := f.old.localRoom(f.room.ID)
	issue := func(seq uint64) RoomReward {
		t.Helper()
		tick, _ := room.State()
		packet := &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: room.Epoch(), Sequence: seq, IssuedTick: uint64(tick), Kind: 1,
		}}}
		payload, err := proto.Marshal(packet)
		if err != nil {
			t.Fatal(err)
		}
		f.wires[f.old].input <- netcode.TransportEvent{Connection: 1, Kind: netcode.Message, Data: payload}
		select {
		case result := <-results:
			return result
		case <-ctx.Done():
			t.Fatal("room did not attempt to commit its result")
			return RoomReward{}
		}
	}
	first := issue(1)
	var storedTick uint64
	var checkpoint []byte
	if err := f.store.db.QueryRowContext(ctx, `SELECT c.tick, c.checkpoint FROM hosted_room_checkpoints c
		JOIN room_reward_results r ON r.room_id = c.room_id AND r.room_epoch = c.room_epoch
		JOIN reward_outbox o ON o.result_id = r.id WHERE r.id = $1 AND r.tick = c.tick`, first.ID).
		Scan(&storedTick, &checkpoint); err != nil || storedTick != first.Tick {
		t.Fatalf("result and checkpoint did not commit at the same tick: %v %v", storedTick, err)
	}
	if _, err := f.store.db.ExecContext(ctx, `ALTER TABLE reward_outbox ADD CONSTRAINT recovery_fixture_reject_new_result
		CHECK (result_id NOT LIKE '`+f.room.ID+`.%' OR result_id = '`+first.ID+`')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.store.db.Exec(`ALTER TABLE reward_outbox DROP CONSTRAINT IF EXISTS recovery_fixture_reject_new_result`)
	})
	failed := issue(2)
	<-room.Done()
	if SQLState(room.Err()) != "23514" {
		t.Fatalf("fixture did not reject the result inside its transaction: %v", room.Err())
	}
	var latest []byte
	if err := f.store.db.QueryRowContext(ctx, `SELECT checkpoint FROM hosted_room_checkpoints WHERE room_id = $1`, f.room.ID).Scan(&latest); err != nil || !bytes.Equal(latest, checkpoint) {
		t.Fatalf("failed result advanced the recovery image: %v", err)
	}
	var marker string
	if err := f.store.db.QueryRowContext(ctx, `SELECT id FROM room_reward_results WHERE id = $1`, failed.ID).Scan(&marker); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed outbox commit saved a result: %v %s", err, marker)
	}
	if _, err := f.store.db.ExecContext(ctx, `ALTER TABLE reward_outbox DROP CONSTRAINT recovery_fixture_reject_new_result`); err != nil {
		t.Fatal(err)
	}
	// Even a newer result written through an independent backend entry point
	// must prevent recovery from an older checkpoint.
	if err := f.store.stageRoomReward(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if err := f.old.network.RemoveRoom(f.room.ID); SQLState(err) != "23514" {
		t.Fatalf("expected the retired runtime to retain the failed result error: %v", err)
	}
	expireRecoveryHost(t, ctx, f, f.old)
	candidate, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.left.directory.claimRecovery(ctx, candidate, rand.Text()); !errors.Is(err, ErrConflict) {
		t.Fatalf("recovery from before a committed result was permitted: %v", err)
	}
}

func TestPostgresRoomCheckpointRetriesAnAbandonedPreparation(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	f := prepareRecoveryDirectory(t, ctx, nil)
	expireRecoveryHost(t, ctx, f, f.old)
	candidate, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.left.directory.claimRecovery(ctx, candidate, rand.Text()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("staged runtime was claimable while the immutable claim was still live: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE hosted_rooms SET recovery_claim_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.left.restoreExpiredRooms(ctx); err != nil {
		t.Fatal(err)
	}
	room, err := f.left.lookup(ctx, f.room.ID)
	if err != nil || room.Node != f.left.node || room.Reconnecting != len(f.characters) {
		t.Fatalf("local sweep did not recover its expired staged claim: %+v %v", room, err)
	}
	f.left.admitMu.Lock()
	defer f.left.admitMu.Unlock()
	for i, character := range f.characters {
		if placed := f.left.placements[character.ID]; placed.room == nil || placed.access.Session != f.players[i].SessionID {
			t.Fatalf("local recovery lost the exact access binding for %s", character.ID)
		}
	}
}

func TestPostgresRoomCheckpointFencesReleaseAcrossStaging(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	f := prepareRecoveryDirectory(t, ctx, nil)
	previous, next := strings.Repeat("a", 64), strings.Repeat("b", 64)
	setRecoveryTestFingerprint(t, ctx, f.right, next)
	expireRecoveryHost(t, ctx, f, f.old)

	assertCandidates := func(host *Rooms, want bool) {
		t.Helper()
		found, err := host.directory.recoveryCandidates(ctx, "")
		if err != nil || slices.Contains(found, f.room.ID) != want {
			t.Fatalf("release %s scanned candidate %s: %v, error %v", host.directory.modeFingerprints[f.room.Mode], f.room.ID, found, err)
		}
	}
	assertCandidates(f.left, true)
	assertCandidates(f.right, false)
	if _, err := f.right.directory.loadRecoveryCandidate(ctx, f.room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("incompatible release loaded a checkpoint: %v", err)
	}
	candidate, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID)
	if err != nil || candidate.Fingerprint != previous {
		t.Fatalf("checkpoint lost the release captured by its authority: %q %v", candidate.Fingerprint, err)
	}
	if _, err := f.right.directory.claimRecovery(ctx, candidate, rand.Text()); !errors.Is(err, ErrConflict) {
		t.Fatalf("incompatible release acquired the expired room: %v", err)
	}
	forged := candidate
	forged.Fingerprint = next
	if _, err := f.right.directory.claimRecovery(ctx, forged, rand.Text()); !errors.Is(err, ErrConflict) {
		t.Fatalf("a stale candidate could change the durable release: %v", err)
	}
	claim, err := f.left.directory.claimRecovery(ctx, candidate, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	// Change the published contract while the staged process still has the
	// original configuration in memory. Both must match before publication.
	if _, err := f.store.db.ExecContext(ctx, `UPDATE room_hosts SET mode_fingerprints = jsonb_build_object('recovery', $1::text)
		WHERE id = $2`, next, f.left.node.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reconstruct(f.left, func(room *netcode.Room) error {
		return f.left.directory.completeRecovery(ctx, claim, room)
	}); !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("a different release advertised a staged checkpoint: %v", err)
	}
	assertDirectoryAuthority(t, ctx, f, nil)
	if _, err := f.store.db.ExecContext(ctx, `UPDATE hosted_rooms SET recovery_claim_until = clock_timestamp() - INTERVAL '1 second'
		WHERE id = $1`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	assertCandidates(f.right, false)
	if _, err := f.right.directory.loadRecoveryCandidate(ctx, f.room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("abandoned preparation inherited the wrong release: %v", err)
	}

	setRecoveryTestFingerprint(t, ctx, f.left, previous)
	assertCandidates(f.left, true)
	if err := f.left.restoreExpiredRooms(ctx); err != nil {
		t.Fatal(err)
	}
	assertDirectoryAuthority(t, ctx, f, f.left)
}

func TestPostgresSchemaRejectsMissingModeFingerprints(t *testing.T) {
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE room_hosts RENAME COLUMN mode_fingerprints TO test_withheld_mode_fingerprints`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		restore, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := store.db.ExecContext(restore, `ALTER TABLE room_hosts RENAME COLUMN test_withheld_mode_fingerprints TO mode_fingerprints`); err != nil {
			t.Error(err)
		}
	})
	err := store.CheckSchema(ctx)
	if err == nil || SQLState(err) != "42703" || !strings.Contains(err.Error(), "check host placement schema") ||
		!strings.Contains(err.Error(), "mode_fingerprints") {
		t.Fatalf("unexpected v1 startup schema check result: %v", err)
	}
}
