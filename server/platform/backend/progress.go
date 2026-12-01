package backend

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const checkpointInterval = 10 * time.Second

func (r *Rooms) checkpoint(ctx context.Context, placed placement, departing bool) error {
	progress := placed.progress
	actor, found := progress.actor.Latest()
	if !found {
		return nil
	}
	if progress.save != nil {
		if err := r.saveActorCheckpoint(ctx, progress, actor, departing); err != nil || progress.worldID != "" {
			return err
		}
	}
	if progress.worldID != "" {
		return r.savePersonalPosition(ctx, placed.room.Name(), progress.worldID, progress.modeKey, progress.character.ID,
			PersonalPosition{X: actor.X, Y: actor.Y, Z: actor.Z})
	}
	if progress.capture == nil {
		return nil
	}
	for range 3 {
		save, err := progress.capture(progress.character, actor)
		if err != nil || save == nil {
			return err
		}
		character := progress.character
		if r.directory == nil {
			err = r.store.SaveCharacter(ctx, character.AccountID, character.ID, character.Revision, save)
		} else {
			directory := r.directory
			err = directory.store.saveCharacterAtHostedSeat(ctx, placed.room.Name(), directory.node.ID, directory.incarnation, character, save)
		}
		if err == nil {
			progress.character.Save.Data = save
			progress.character.Revision++
			return nil
		}
		if !errors.Is(err, ErrConflict) {
			return err
		}
		// A retry after an uncertain commit, or an independent update to
		// the profile, must reapply only the fields this room owns.
		latest, err := r.store.Character(ctx, character.AccountID, character.ID)
		if err != nil {
			return err
		}
		progress.character = latest
	}
	return ErrConflict
}

func (r *Rooms) saveActorCheckpoint(ctx context.Context, progress *characterProgress, actor netcode.ActorState, departing bool) error {
	_, err := InTx(ctx, r.store, func(tx *sql.Tx) (struct{}, error) {
		if d := r.directory; d != nil {
			var held string
			err := tx.QueryRowContext(ctx, `SELECT s.character_id FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
				JOIN room_hosts h ON r.host_id=h.id WHERE s.character_id=$1 AND r.id=$2 AND r.mode_key=$3
				AND h.id=$4 AND h.incarnation=$5 AND h.lease_until > clock_timestamp() FOR SHARE OF s,r,h`,
				progress.character.ID, progress.view.ID, progress.view.Mode, d.node.ID, d.incarnation).Scan(&held)
			if IsMissing(err) {
				return struct{}{}, nil
			}
			if err != nil {
				return struct{}{}, err
			}
		}
		if progress.worldID != "" {
			point := PersonalPosition{X: actor.X, Y: actor.Y, Z: actor.Z}
			if err := worlds.WritePersonalPosition(ctx, tx, progress.worldID, progress.character.ID, progress.modeKey, point); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, progress.save(ctx, tx, progress.view, progress.character, actor, departing)
	})
	return err
}
