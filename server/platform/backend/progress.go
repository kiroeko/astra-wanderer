package backend

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const checkpointInterval = 10 * time.Second

func (r *Rooms) checkpoint(ctx context.Context, placed placement) error {
	progress := placed.progress
	actor, found := progress.actor.Latest()
	if !found {
		return nil
	}
	if progress.worldID != "" {
		return r.savePersonalPosition(ctx, placed.room.Name(), progress.worldID, progress.modeKey, progress.character.ID,
			PersonalPosition{X: actor.X, Z: actor.Z})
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
			err = r.directory.saveCharacter(ctx, placed.room.Name(), character, save)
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

func (d *roomDirectory) saveCharacter(ctx context.Context, room string, character Character, data json.RawMessage) error {
	save, err := EncodeSave(data)
	if err != nil {
		return err
	}
	result, err := d.store.db.ExecContext(ctx, `WITH live_seat AS (
		SELECT s.character_id FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id
		JOIN room_hosts h ON h.id = r.host_id WHERE s.character_id = $3 AND r.id = $5
		  AND h.id = $6 AND h.incarnation = $7 AND h.lease_until > clock_timestamp()
		FOR SHARE OF s, r, h
	)
		UPDATE characters c SET save_data = $1, save_version = c.save_version + 1 FROM live_seat
		WHERE c.account_id = $2 AND c.id = live_seat.character_id AND c.save_version = $4`,
		save, character.AccountID, character.ID, character.Revision, room, d.node.ID, d.incarnation)
	return ChangedSave(result, err)
}
