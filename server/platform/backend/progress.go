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
	result, err := d.store.db.ExecContext(ctx, `UPDATE characters c
		JOIN hosted_seats s ON s.character_id = c.id
		JOIN hosted_rooms r ON r.id = s.room_id
		JOIN room_hosts h ON h.id = r.host_id
		SET c.save_data = ?, c.save_version = c.save_version + 1
		WHERE c.account_id = ? AND c.id = ? AND c.save_version = ? AND r.id = ?
		  AND h.id = ? AND h.incarnation = ? AND h.lease_until > UTC_TIMESTAMP(6)`,
		save, character.AccountID, character.ID, character.Revision, room, d.node.ID, d.incarnation)
	return ChangedSave(result, err)
}
