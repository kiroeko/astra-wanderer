package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const (
	checkpointCaptureBatch = 32
	checkpointRestoreBatch = 8
	checkpointTaskTimeout  = 250 * time.Millisecond
)

func (r *Rooms) capturesRecoveryCheckpoints() bool {
	return r.network != nil && r.directory != nil && len(r.directory.recoveryModes) != 0
}

func (d *roomDirectory) recoveryEnabled(view roomdirectory.RoomView) bool {
	return view.ParentRoom == "" && d.recoveryModes[view.Mode] != "" &&
		view.Personal == d.personalRecovery[view.Mode] && (view.WorldID != "") == view.Personal
}

// The room has processed the departure before this call. Its published frame
// can still be one tick behind, so fence any image through that frame.
func nextSeatCheckpointTick(room *netcode.Room) uint64 {
	if room == nil || !room.RecoveryEnabled() {
		return 0
	}
	tick, _ := room.State()
	return uint64(tick) + 1
}

func (d *roomDirectory) releaseSeat(ctx context.Context, room, character string, firstValidTick uint64) error {
	if firstValidTick != 0 {
		return d.seats().ReleaseAtCheckpointBoundary(ctx, d.seatAuthority(), room, character, firstValidTick)
	}
	return d.seats().Release(ctx, d.incarnation, room, character)
}

// Capture runs outside both the lease worker and the room tick. Only the
// synchronous memory snapshot is handled by the room, never the SQL write.
func (r *Rooms) captureRecoveryCheckpoints(ctx context.Context) error {
	if !r.LeaseActive() || !r.mu.TryRLock() {
		return nil
	}
	if r.draining {
		r.mu.RUnlock()
		return nil
	}
	items := make(map[string]*netcode.Room)
	for id, item := range r.items {
		if r.directory.recoveryEnabled(roomdirectory.RoomView{CreateRoom: item.definition, ParentRoom: item.parentRoom, WorldID: item.worldID}) &&
			!item.room.Closed() && !item.room.Terminating() {
			occupancy := item.room.Occupancy()
			if occupancy.Connected+occupancy.Reconnecting > 0 && occupancy.Reserved == 0 {
				items[id] = item.room
			}
		}
	}
	r.mu.RUnlock()
	var failures []error
	ids := slices.Sorted(maps.Keys(items))
	start, found := slices.BinarySearch(ids, r.checkpointCaptureAfter)
	if found {
		start++
	}
	for i := 0; i < min(len(ids), checkpointCaptureBatch) && ctx.Err() == nil; i++ {
		id := ids[(start+i)%len(ids)]
		r.checkpointCaptureAfter = id
		work, cancel := context.WithTimeout(ctx, checkpointTaskTimeout)
		data, err := items[id].Checkpoint(work)
		if err == nil {
			err = r.directory.saveCheckpoint(work, data)
		}
		cancel()
		if !ordinaryRecoveryRace(err) {
			failures = append(failures, fmt.Errorf("capture %s: %w", id, err))
		}
	}
	return errors.Join(failures...)
}

func (r *Rooms) restoreExpiredRooms(ctx context.Context) error {
	if r.Draining() {
		return nil
	}
	ids, err := r.directory.recoveryCandidates(ctx, r.checkpointRestoreAfter)
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		r.checkpointRestoreAfter = id
		work, cancel := context.WithTimeout(ctx, checkpointTaskTimeout)
		candidate, err := r.directory.loadRecoveryCandidate(work, id)
		if err == nil {
			err = r.restoreRoom(work, candidate)
		}
		cancel()
		if !ordinaryRecoveryRace(err) {
			failures = append(failures, fmt.Errorf("recover %s: %w", id, err))
		}
	}
	return errors.Join(failures...)
}

func (d *roomDirectory) recoveryCandidates(ctx context.Context, after string) ([]string, error) {
	modes := slices.Sorted(maps.Keys(d.recoveryModes))
	fingerprints := make([]string, len(modes))
	for i, mode := range modes {
		fingerprints[i] = d.modeFingerprints[mode]
	}
	return d.projection().RecoveryCandidates(ctx, modes, fingerprints, checkpointLeaseLagSeconds, after, checkpointRestoreBatch)
}

func ordinaryRecoveryRace(err error) bool {
	return err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict) || errors.Is(err, ErrForbidden) ||
		errors.Is(err, ErrUnauthorized) || errors.Is(err, roomdirectory.ErrUnavailable) || errors.Is(err, netcode.ErrRoomClosed) ||
		errors.Is(err, netcode.ErrRoomRecoveryPending) || errors.Is(err, netcode.ErrRoomBusy)
}

func (r *Rooms) restoreRoom(ctx context.Context, candidate retainedRoomCheckpoint) error {
	mode, exists := r.modes[candidate.Mode]
	if !exists || mode.Options.Recovery == nil || !r.directory.recoveryEnabled(candidate.View) {
		return ErrInvalid
	}
	if candidate.Fingerprint != r.directory.modeFingerprints[mode.Key] {
		return ErrConflict
	}
	if !r.admitMu.TryLock() {
		return netcode.ErrRoomBusy
	}
	defer r.admitMu.Unlock()
	if !r.mu.TryLock() {
		return netcode.ErrRoomBusy
	}
	defer r.mu.Unlock()
	if r.draining || !r.LeaseActive() || r.items[candidate.Room].room != nil || r.network.PeerCount() >= r.network.Limits().MaxConnections {
		return netcode.ErrRoomBusy
	}
	if err := r.initializeRoomAccess(ctx); err != nil {
		return err
	}
	options := r.roomOptions(mode)
	if candidate.View.Personal {
		var err error
		options, err = r.preparePersonalWorldOptions(ctx, mode, options, candidate.View.WorldID, candidate.Room)
		if err != nil {
			return err
		}
	}
	options.Recovery.Checkpoint = candidate.Data
	options.Recovery.ResumeBy = candidate.RecoverUntil
	options.Recovery.CheckResume = func(ctx context.Context, character string) (bool, error) {
		ctx, cancel := context.WithTimeout(ctx, checkpointTaskTimeout)
		defer cancel()
		return r.directory.recoveryResumeAllowed(ctx, candidate.Room, character)
	}
	placements := make(map[string]placement)
	options.Recovery.Publish = func(room *netcode.Room) error {
		var claim roomRecoveryClaim
		token := rand.Text()
		if err := CommitIdempotent(ctx, checkpointTaskTimeout, func(work context.Context) error {
			var err error
			claim, err = r.directory.claimRecovery(work, candidate, token)
			return err
		}); err != nil {
			return err
		}
		return CommitIdempotent(ctx, checkpointTaskTimeout, func(work context.Context) error {
			return r.directory.publishRecovery(work, claim, room, func(tx *sql.Tx, seats []recoverySeatAccess) error {
				return r.prepareRecoveryPlacements(work, tx, mode, room, seats, placements, candidate.View)
			})
		})
	}
	room, err := r.network.AddRoom(candidate.Room, options)
	if err != nil {
		return err
	}
	for id, placed := range placements {
		r.setPlacement(id, placed)
	}
	item := roomInstance{control: newRoomControlGate(), room: room, owner: candidate.View.Owner, definition: candidate.View.CreateRoom,
		createRequest: candidate.Original, requestID: candidate.RequestKey, matchRoom: candidate.MatchRoom, worldID: candidate.View.WorldID, idleSince: time.Now(), used: true}
	r.items[candidate.Room] = item
	r.indexPersonalMap(item)
	return nil
}

func (r *Rooms) prepareRecoveryPlacements(ctx context.Context, tx *sql.Tx, mode Mode, room *netcode.Room,
	seats []recoverySeatAccess, placements map[string]placement, view roomdirectory.RoomView) error {
	for _, seat := range seats {
		if r.placementOf(seat.Character).room != nil || r.bans[seat.Account].After(time.Now()) {
			return ErrConflict
		}
		placed := placement{room: room, account: seat.Account, personalWorld: view.WorldID,
			access: admission.AccessState{Generation: seat.Generation, Session: seat.Session, Valid: true}}
		if len(seat.TakeoverResumeHash) != 0 {
			var resume [32]byte
			copy(resume[:], seat.TakeoverResumeHash)
			if err := room.BindRecoveredSeatResume(seat.Character, resume); err != nil {
				return err
			}
			placed.takeoverResumeHash = resume
		}
		if mode.Checkpoint != nil || mode.SaveActor != nil {
			character, err := ReadCharacterInTx(ctx, tx, seat.Account, seat.Character)
			if err != nil {
				return err
			}
			progress := new(netcode.ActorCheckpoint)
			if err := room.BindRecoveredActor(seat.Character, progress); err != nil {
				return err
			}
			placed.progress = &characterProgress{character: character, actor: progress,
				capture: mode.Checkpoint, save: mode.SaveActor, view: view, nextSave: time.Now().Add(checkpointInterval), modeKey: mode.Key}
			if view.Personal {
				placed.progress.worldID = view.WorldID
			}
		}
		placements[seat.Character] = placed
	}
	return nil
}
