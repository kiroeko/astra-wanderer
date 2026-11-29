package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const checkpointRecoveryWindow = 45 * time.Second
const checkpointMaximumLag = 5 * time.Second
const recoveryStageWindow = 2 * time.Second

const checkpointLeaseLagSeconds = int64((checkpointRecoveryWindow - hostLease - checkpointMaximumLag) / time.Second)

type retainedRoomCheckpoint = roomdirectory.RetainedCheckpoint
type roomRecoveryClaim = roomdirectory.RecoveryClaim
type recoverySeatAccess = roomdirectory.RecoverySeatAccess

type roomRewardCheckpoint struct {
	image       roomdirectory.RecoveryImage
	incarnation string
}

func (c roomRewardCheckpoint) write(ctx context.Context, tx *sql.Tx, mode string) error {
	return directoryError(roomdirectory.SaveRewardCheckpointTx(ctx, tx, c.image, c.incarnation, mode, checkpointRecoveryWindow))
}

func checkRoomCheckpoint(data []byte) (roomdirectory.RecoveryImage, error) {
	identity, err := netcode.InspectRecoveryCheckpoint(data)
	if err != nil || len(identity.Principals) == 0 {
		return roomdirectory.RecoveryImage{}, ErrInvalid
	}
	return roomdirectory.RecoveryImage{RecoveryCheckpointIdentity: identity, Data: data, Digest: sha256.Sum256(data)}, nil
}

func (d *roomDirectory) recoveryAuthority() roomdirectory.RecoveryAuthority {
	return roomdirectory.RecoveryAuthority{Host: d.node.ID, Incarnation: d.incarnation,
		Rulesets: d.recoveryModes, Fingerprints: d.modeFingerprints}
}

// saveCheckpoint is a gated storage primitive. A coordinator must arrange the
// durable input/result boundary before enabling periodic capture in production.
func (d *roomDirectory) saveCheckpoint(ctx context.Context, data []byte) error {
	image, err := checkRoomCheckpoint(data)
	if err != nil {
		return err
	}
	_, err = InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, roomdirectory.SaveCheckpointTx(ctx, tx, d.recoveryAuthority(), image, checkpointRecoveryWindow)
	})
	return directoryError(err)
}

// loadRecoveryCandidate reads a retained image for staging. It grants no
// authority and may be called by more than one eligible replacement.
func (d *roomDirectory) loadRecoveryCandidate(ctx context.Context, id string) (retainedRoomCheckpoint, error) {
	candidate, err := d.projection().LoadRetainedCheckpoint(ctx, id, checkpointLeaseLagSeconds, d.modeFingerprints)
	if err != nil {
		return retainedRoomCheckpoint{}, directoryError(err)
	}
	if candidate.View.WorldID != "" && !d.recoveryEnabled(candidate.View) {
		return retainedRoomCheckpoint{}, fmt.Errorf("invalid stored room metadata: %w", ErrConflict)
	}
	return candidate, nil
}

func (d *roomDirectory) recoveryResumeAllowed(ctx context.Context, room, character string) (bool, error) {
	return d.projection().RecoveryResumeAllowed(ctx, room, character, d.node.ID, d.incarnation)
}

// claimRecovery transfers an exact expired checkpoint under the source and
// destination lease locks. Its destination is reserved but remains hidden.
// The caller prepares an offline runtime before taking this claim.
func (d *roomDirectory) claimRecovery(ctx context.Context, candidate retainedRoomCheckpoint, token string) (roomRecoveryClaim, error) {
	if candidate.Digest != sha256.Sum256(candidate.Data) || len(token) != 26 || !ValidKey(token, 26) {
		return roomRecoveryClaim{}, ErrInvalid
	}
	if candidate.Fingerprint != d.modeFingerprints[candidate.Mode] {
		return roomRecoveryClaim{}, ErrConflict
	}
	identity, err := netcode.InspectRecoveryCheckpoint(candidate.Data)
	if err != nil || identity.Room != candidate.Room || len(identity.Principals) == 0 || d.recoveryModes[candidate.Mode] != identity.Ruleset {
		return roomRecoveryClaim{}, ErrInvalid
	}
	claim, err := InTx(ctx, d.store, func(tx *sql.Tx) (roomRecoveryClaim, error) {
		return roomdirectory.ClaimRecoveryTx(ctx, tx, d.recoveryAuthority(), candidate, token, identity, checkpointLeaseLagSeconds, recoveryStageWindow)
	})
	return claim, directoryError(err)
}

// completeRecovery exposes the new endpoint from the staged runtime's Publish
// hook after checking the exact reconstructed image and current seat access.
func (d *roomDirectory) completeRecovery(ctx context.Context, claim roomRecoveryClaim, room *netcode.Room) error {
	return d.publishRecovery(ctx, claim, room, nil)
}

func (d *roomDirectory) publishRecovery(ctx context.Context, claim roomRecoveryClaim, room *netcode.Room,
	prepare func(*sql.Tx, []recoverySeatAccess) error) error {
	if room == nil || room.Closed() || room.Name() != claim.Room || !room.RestoredFromCheckpoint(claim.Digest) {
		return ErrInvalid
	}
	occupancy := room.Occupancy()
	ready := roomdirectory.Occupancy{Capacity: occupancy.Capacity, Connected: occupancy.Connected, Reconnecting: occupancy.Reconnecting,
		Reserved: occupancy.Reserved, Accepting: occupancy.Accepting, ReservationSeconds: int(occupancy.ReservationTTL / time.Second)}
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, roomdirectory.PublishRecoveryTx(ctx, tx, d.recoveryAuthority(), claim, room.Epoch(), ready, d.node, prepare)
	})
	return directoryError(err)
}
