package backend

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/gameplay/combat"
	"github.com/kiroeko/astra-wanderer/server/netcode"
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
		// the profile, must reapply only the map fields this room owns.
		latest, err := r.store.Character(ctx, character.AccountID, character.ID)
		if err != nil {
			return err
		}
		progress.character = latest
	}
	return ErrConflict
}

func (d *roomDirectory) saveCharacter(ctx context.Context, room string, character Character, data json.RawMessage) error {
	save, err := encodeSave(data)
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
	return changedSave(result, err)
}

// PositionProgress adapts a persistent character profile to a named map.
// The arena, for example, restores position and base attributes while the
// simulation owns current health, timed buffs and attack cooldowns.
func PositionProgress(mapID string) (func(Character) ([]byte, error), func(Character, netcode.ActorState) (json.RawMessage, error)) {
	admission := func(character Character) ([]byte, error) {
		var data struct {
			Attributes combat.FighterAttributes        `json:"attributes"`
			Positions  map[string]combat.SpawnPosition `json:"positions"`
		}
		if err := json.Unmarshal(character.Save.Data, &data); err != nil {
			return nil, errors.Join(ErrInvalid, err)
		}
		profile := combat.PlayerProfile{Attributes: data.Attributes}
		if point, found := data.Positions[mapID]; found {
			profile.Spawn = &point
		}
		if err := profile.Validate(); err != nil {
			return nil, errors.Join(ErrInvalid, err)
		}
		return json.Marshal(profile)
	}
	checkpoint := func(character Character, actor netcode.ActorState) (json.RawMessage, error) {
		var data map[string]json.RawMessage
		if err := json.Unmarshal(character.Save.Data, &data); err != nil {
			return nil, err
		}
		positions := make(map[string]json.RawMessage)
		if value, found := data["positions"]; found {
			if err := json.Unmarshal(value, &positions); err != nil {
				return nil, err
			}
			if positions == nil {
				positions = make(map[string]json.RawMessage)
			}
		}
		position := combat.SpawnPosition{X: actor.X, Z: actor.Z}
		if value, found := positions[mapID]; found {
			var previous combat.SpawnPosition
			if err := json.Unmarshal(value, &previous); err != nil {
				return nil, err
			}
			if previous == position {
				return nil, nil
			}
		}
		encoded, err := json.Marshal(position)
		if err != nil {
			return nil, err
		}
		positions[mapID] = encoded
		data["positions"], err = json.Marshal(positions)
		if err != nil {
			return nil, err
		}
		return json.Marshal(data)
	}
	return admission, checkpoint
}
