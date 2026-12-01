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
	// Serialize the position bookmark, per-world safety point and all roster
	// samples. A visitor or a transient activity keeps the previous own world.
	if err := tx.QueryRowContext(ctx, `SELECT world_id FROM player_saves WHERE account_id=$1 FOR UPDATE`, profile.AccountID).Scan(&save.WorldID); err != nil {
		return err
	}
	save, err = readPlayerSave(ctx, tx, profile.AccountID)
	if err != nil {
		return err
	}
	home, err := readMainWorld(ctx, tx, profile.AccountID, room.WorldID)
	if err != nil && !postgres.IsMissing(err) {
		return err
	}
	if home.ID != "" {
		save.WorldID, save.WorldMode, save.SafePosition, save.RevivalPoint = home.ID, home.Mode, home.SafePosition, home.RevivalPoint
	}
	ownMain := room.Personal && home.ID != "" && room.Mode == home.Mode
	point := exploration.Point{X: actor.X, Z: actor.Z}
	fighter := combat.ReadView(actor)
	if s.hasCampaignVitals(room) && fighter.GetMaxHealth() > 0 {
		if save.RevivalRoom == room.ID && save.revivalActor == uint32(actor.ID) && save.revivalRevision == actor.MotionRevision {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health) VALUES ($1,$2)
			ON CONFLICT (character_id) DO UPDATE SET health=EXCLUDED.health WHERE player_character_vitals.health<>EXCLUDED.health`,
			profile.ID, fighter.GetHealth()); err != nil {
			return err
		}
		if ownMain && fighter.GetHealth() > 0 && s.layouts[room.Mode].SafeToReturn(point) {
			if _, err := tx.ExecContext(ctx, `UPDATE player_main_worlds SET safe_x=$2,safe_y=$3,safe_z=$4
				WHERE world_id=$1 AND (safe_x,safe_y,safe_z) IS DISTINCT FROM ($2,$3,$4)`, home.ID, actor.X, actor.Y, actor.Z); err != nil {
				return err
			}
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
	_, err = tx.ExecContext(ctx, `UPDATE player_saves SET resume_character_id=$2::varchar,away=$3,world_id=$4::varchar
		WHERE account_id=$1 AND (resume_character_id,away,world_id) IS DISTINCT FROM ($2::varchar,$3,$4::varchar)`,
		profile.AccountID, profile.ID, !ownMain, save.WorldID)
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
	home, err := readMainWorld(ctx, s.Store.DB(), profile.AccountID, room.WorldID)
	if err != nil && !postgres.IsMissing(err) {
		return nil, err
	}
	returning := home.ID != "" && home.ID == save.WorldID && (save.Away || save.Reviving)
	if home.ID != "" && home.Mode == room.Mode && (returning || restore.Spawn == nil || !s.layouts[room.Mode].Walkable(*restore.Spawn)) {
		fallback := exploration.Point{X: home.SafePosition.X, Z: home.SafePosition.Z}
		if returning && save.Reviving {
			fallback = exploration.Point{X: save.Position.X, Z: save.Position.Z}
		}
		if !s.layouts[room.Mode].Walkable(fallback) {
			fallback = s.layouts[room.Mode].Camp
		}
		restore.Spawn, restore.SpawnY = &fallback, 0
	}
	return json.Marshal(restore)
}
