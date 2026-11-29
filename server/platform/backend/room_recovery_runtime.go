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
	rows, err := d.store.db.QueryContext(ctx, `SELECT r.id FROM hosted_rooms r JOIN room_hosts h ON r.host_id = h.id
		JOIN hosted_room_checkpoints cp ON cp.room_id = r.id AND cp.holder_incarnation = h.incarnation
		JOIN unnest($1::text[], $5::text[]) AS supported(mode_key, fingerprint)
			ON supported.mode_key = r.mode_key AND supported.fingerprint = cp.mode_fingerprint
		WHERE r.checkpoint_enabled AND `+eligibleRecoverySource+`
		AND cp.recover_until > clock_timestamp() AND `+recentRecoveryImage+`
		ORDER BY (r.id <= $3), r.id LIMIT $4`, modes, checkpointLeaseLagSeconds, after, checkpointRestoreBatch, fingerprints)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func ordinaryRecoveryRace(err error) bool {
	return err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict) || errors.Is(err, ErrForbidden) ||
		errors.Is(err, ErrUnauthorized) || errors.Is(err, roomdirectory.ErrUnavailable) || errors.Is(err, netcode.ErrRoomClosed) ||
		errors.Is(err, netcode.ErrRoomRecoveryPending) || errors.Is(err, netcode.ErrRoomBusy)
}

func (r *Rooms) restoreRoom(ctx context.Context, candidate retainedRoomCheckpoint) error {
	mode, exists := r.modes[candidate.mode]
	if !exists || mode.Options.Recovery == nil || !r.directory.recoveryEnabled(candidate.view) {
		return ErrInvalid
	}
	if candidate.fingerprint != r.directory.modeFingerprints[mode.Key] {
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
	if r.draining || !r.LeaseActive() || r.items[candidate.room].room != nil || r.network.PeerCount() >= r.network.Limits().MaxConnections {
		return netcode.ErrRoomBusy
	}
	if len(r.placements) == 0 {
		bookmark, err := r.store.roomAccessBookmark(ctx)
		if err != nil {
			return err
		}
		r.roomAccessAfter = bookmark
	}

	options := r.roomOptions(mode)
	if candidate.view.Personal {
		var err error
		options, err = r.preparePersonalWorldOptions(ctx, mode, options, candidate.view.WorldID, candidate.room)
		if err != nil {
			return err
		}
	}
	options.Recovery.Checkpoint = candidate.data
	options.Recovery.ResumeBy = candidate.recoverUntil
	options.Recovery.CheckResume = func(ctx context.Context, character string) (bool, error) {
		ctx, cancel := context.WithTimeout(ctx, checkpointTaskTimeout)
		defer cancel()
		return r.directory.recoveryResumeAllowed(ctx, candidate.room, character)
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
				return r.prepareRecoveryPlacements(work, tx, mode, room, seats, placements, candidate.view.WorldID)
			})
		})
	}
	room, err := r.network.AddRoom(candidate.room, options)
	if err != nil {
		return err
	}
	for id, placed := range placements {
		r.placements[id] = placed
	}
	r.items[candidate.room] = roomInstance{control: newRoomControlGate(), room: room, owner: candidate.view.Owner, definition: candidate.view.CreateRoom,
		createRequest: candidate.original, requestID: candidate.requestKey, matchRoom: candidate.matchRoom, worldID: candidate.view.WorldID, idleSince: time.Now()}
	return nil
}

func (r *Rooms) prepareRecoveryPlacements(ctx context.Context, tx *sql.Tx, mode Mode, room *netcode.Room,
	seats []recoverySeatAccess, placements map[string]placement, world string) error {
	for _, seat := range seats {
		if r.placements[seat.id].room != nil || r.bans[seat.owner].After(time.Now()) {
			return ErrConflict
		}
		placed := placement{room: room, account: seat.owner, personalWorld: world,
			access: admission.AccessState{Generation: seat.generation, Session: seat.session, Valid: true}}
		if mode.Checkpoint != nil {
			character, err := ScanCharacter(tx.QueryRowContext(ctx, `SELECT `+CharacterColumns+` FROM characters WHERE id = $1 AND account_id = $2`, seat.id, seat.owner))
			if err != nil {
				return err
			}
			progress := new(netcode.ActorCheckpoint)
			if err := room.BindRecoveredActor(seat.id, progress); err != nil {
				return err
			}
			placed.progress = &characterProgress{character: character, actor: progress,
				capture: mode.Checkpoint, nextSave: time.Now().Add(checkpointInterval), worldID: world, modeKey: mode.Key}
		}
		placements[seat.id] = placed
	}
	return nil
}
