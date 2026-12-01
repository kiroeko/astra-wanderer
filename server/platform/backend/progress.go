package backend

import (
	"context"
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
			PersonalPosition{X: actor.X, Y: actor.Y, Z: actor.Z})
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
