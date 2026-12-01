package game

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func inOwnMainWorld(save PlayerSave, room directory.RoomView) bool {
	return room.Personal && room.WorldID == save.WorldID && room.Mode == save.WorldMode
}

func (s *Service) hasCampaignVitals(room directory.RoomView) bool {
	layout := s.layouts[room.Mode]
	return room.Personal && layout != nil && layout.Spatial == nil
}

// SavePlayerActor records only authority-approved actor data. A separate safe
// point survives progress in child maps, private tasks and visitor worlds.
func (s *Service) SavePlayerActor(ctx context.Context, tx *sql.Tx, room directory.RoomView,
	profile characters.Profile, actor netcode.ActorState, departing bool) error {
	save, err := readPlayerSave(ctx, tx, profile.AccountID)
	if postgres.IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if departing {
		for _, quest := range s.quests {
			if !quest.Required && quest.restrictsActivity() && room.Mode != save.WorldMode {
				if _, err := tx.ExecContext(ctx, `UPDATE player_quests SET entered=FALSE,playing=FALSE
					WHERE account_id=$1 AND quest_key=$2 AND entered AND NOT (playing AND $3)`,
					profile.AccountID, quest.Key, quest.Kind == "main"); err != nil {
					return err
				}
			}
		}
	}
	ownMain := inOwnMainWorld(save, room)
	point := exploration.Point{X: actor.X, Z: actor.Z}
	safe := save.SafePosition
	fighter := combat.ReadView(actor)
	if s.hasCampaignVitals(room) && fighter.GetMaxHealth() > 0 {
		// Serialize a wipe and the individual health samples of that roster.
		if err := tx.QueryRowContext(ctx, `SELECT world_id FROM player_saves WHERE account_id=$1 FOR UPDATE`, profile.AccountID).Scan(&save.WorldID); err != nil {
			return err
		}
		save, err = readPlayerSave(ctx, tx, profile.AccountID)
		if err != nil {
			return err
		}
		ownMain, safe = inOwnMainWorld(save, room), save.SafePosition
		if save.RevivalRoom == room.ID && save.revivalActor == uint32(actor.ID) && save.revivalRevision == actor.MotionRevision {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health) VALUES ($1,$2)
			ON CONFLICT (character_id) DO UPDATE SET health=EXCLUDED.health WHERE player_character_vitals.health<>EXCLUDED.health`,
			profile.ID, fighter.GetHealth()); err != nil {
			return err
		}
		if ownMain && fighter.GetHealth() > 0 && s.layouts[room.Mode].SafeToReturn(point) {
			safe = worlds.PersonalPosition{X: actor.X, Y: actor.Y, Z: actor.Z}
		}
		if departing && fighter.GetHealth() == 0 && !save.Reviving {
			if err := s.saveRevival(ctx, tx, profile.AccountID, profile.ID, save, ownMain,
				worlds.PersonalPosition{X: actor.X, Y: actor.Y, Z: actor.Z}); err != nil {
				return err
			}
		}
		if save.Reviving && fighter.GetHealth() > 0 && (ownMain || save.RevivalRoom == room.ID) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM player_revival_resume WHERE account_id=$1`, profile.AccountID); err != nil {
				return err
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_saves SET resume_character_id=$2::varchar,away=$3,safe_x=$4,safe_y=$5,safe_z=$6
		WHERE account_id=$1 AND (resume_character_id,away,safe_x,safe_y,safe_z) IS DISTINCT FROM ($2::varchar,$3,$4,$5,$6)`,
		profile.AccountID, profile.ID, !ownMain, safe.X, safe.Y, safe.Z)
	return err
}

func (s *Service) restorePlayerActor(ctx context.Context, room directory.RoomView, profile characters.Profile, raw []byte) ([]byte, error) {
	if !s.hasCampaignVitals(room) {
		return raw, nil
	}
	var restore combat.PlayerProfile
	if err := json.Unmarshal(raw, &restore); err != nil {
		return nil, err
	}
	restore.Campaign = true
	var health int32
	err := s.Store.DB().QueryRowContext(ctx, `SELECT health FROM player_character_vitals WHERE character_id=$1`, profile.ID).Scan(&health)
	if err == nil {
		restore.Health = &health
	} else if !postgres.IsMissing(err) {
		return nil, err
	}
	save, err := readPlayerSave(ctx, s.Store.DB(), profile.AccountID)
	if err != nil && !postgres.IsMissing(err) {
		return nil, err
	}
	if inOwnMainWorld(save, room) && (save.Away || save.Reviving || restore.Spawn == nil || !s.layouts[room.Mode].Walkable(*restore.Spawn)) {
		fallback := exploration.Point{X: save.SafePosition.X, Z: save.SafePosition.Z}
		if save.Reviving {
			fallback = exploration.Point{X: save.Position.X, Z: save.Position.Z}
		}
		if !s.layouts[room.Mode].Walkable(fallback) {
			fallback = s.layouts[room.Mode].Camp
		}
		restore.Spawn, restore.SpawnY = &fallback, 0
	}
	return json.Marshal(restore)
}
