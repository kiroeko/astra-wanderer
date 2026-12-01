package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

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
	return layout != nil && layout.Spatial == nil && (room.Personal || s.worldPolicies[room.Mode].EndsWhenVacant())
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
	// Serialize the position bookmark, per-world safety point and all roster
	// samples. A visitor or a transient activity keeps the previous own world.
	if err := tx.QueryRowContext(ctx, `SELECT world_id FROM player_saves WHERE account_id=$1 FOR UPDATE`, profile.AccountID).Scan(&save.WorldID); err != nil {
		return err
	}
	if departing {
		for _, quest := range s.quests {
			if quest.Kind != "main" && quest.RoomVariant == room.Mode {
				if _, err := tx.ExecContext(ctx, `UPDATE player_quests SET entered=FALSE,playing=FALSE
					WHERE account_id=$1 AND quest_key=$2 AND entered`, profile.AccountID, quest.Key); err != nil {
					return err
				}
			}
		}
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
	layout := s.layouts[room.Mode]
	ownPermanent := room.Personal && layout != nil && home.ID != "" && (room.Mode == home.Mode || layout.Parent == home.Mode)
	ownMain := ownPermanent && room.Mode == home.Mode
	resumeMap := save.WorldMode
	if ownPermanent {
		resumeMap = room.Mode
	}
	point := exploration.Point{X: actor.X, Z: actor.Z}
	fighter := combat.ReadView(actor)
	active := save.ResumeCharacterID
	if s.hasCampaignVitals(room) && fighter.GetMaxHealth() > 0 {
		if save.RevivalRoom == room.ID && save.revivalActor == uint32(actor.ID) && save.revivalRevision == actor.MotionRevision {
			return nil
		}
		active = profile.ID
		if len(actor.SeatData) != 0 {
			var formation combat.FormationProgress
			if err := json.Unmarshal(actor.SeatData, &formation); err != nil {
				return err
			}
			active = formation.Active
			if !slices.Contains(formation.Slots, active) || fighter.GetCharacterId() != active {
				return postgres.ErrConflict
			}
			if err := selectFormation(ctx, tx, profile.AccountID, formation.ID, active); err != nil {
				return err
			}
			if err := saveCharacterBonds(ctx, tx, profile.AccountID, room.ID, actor.ControlledBy, formation.Control); err != nil {
				return err
			}
			for _, character := range slices.Sorted(maps.Keys(formation.Health)) {
				if err := saveCharacterHealth(ctx, tx, profile.AccountID, character, formation.Health[character]); err != nil {
					return err
				}
			}
			if ownPermanent && active != profile.ID {
				position := worlds.PersonalPosition{X: actor.X, Y: actor.Y, Z: actor.Z}
				if err := worlds.WritePersonalPosition(ctx, tx, home.ID, active, room.Mode, position); err != nil {
					return err
				}
			}
		} else if err := saveCharacterHealth(ctx, tx, profile.AccountID, active, fighter.GetHealth()); err != nil {
			return err
		}
		if ownMain && fighter.GetHealth() > 0 && layout.SafeToReturn(point) {
			if _, err := tx.ExecContext(ctx, `UPDATE player_main_worlds SET safe_x=$2,safe_y=$3,safe_z=$4
				WHERE world_id=$1 AND (safe_x,safe_y,safe_z) IS DISTINCT FROM ($2,$3,$4)`, home.ID, actor.X, actor.Y, actor.Z); err != nil {
				return err
			}
		}
		if departing && fighter.GetHealth() == 0 && !save.Reviving {
			if err := s.saveRevival(ctx, tx, profile.AccountID, active, save, ownMain,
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
	_, err = tx.ExecContext(ctx, `UPDATE player_saves SET resume_character_id=$2::varchar,away=$3,world_id=$4::varchar,resume_map_key=$5::varchar
		WHERE account_id=$1 AND (resume_character_id,away,world_id,resume_map_key)
			IS DISTINCT FROM ($2::varchar,$3,$4::varchar,$5::varchar)`,
		profile.AccountID, active, !ownPermanent, save.WorldID, resumeMap)
	return err
}

func saveCharacterHealth(ctx context.Context, tx *sql.Tx, account, character string, health int32) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health)
		SELECT id,$3 FROM characters WHERE account_id=$1 AND id=$2
		ON CONFLICT (character_id) DO UPDATE SET health=EXCLUDED.health
		WHERE player_character_vitals.health<>EXCLUDED.health`, account, character, health)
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
	layout := s.layouts[room.Mode]
	if home.ID != "" && (home.Mode == room.Mode || layout.Parent == home.Mode) {
		catalog, err := layout.CollisionCatalog()
		if err != nil {
			return nil, err
		}
		var opened map[string]bool
		if catalog.HasPuzzleDoors() {
			opened, err = readOpenMechanisms(ctx, s.Store.DB(), room.WorldID, room.Mode)
			if err != nil {
				return nil, err
			}
		}
		returning := home.ID == save.WorldID && (save.Away || save.Reviving)
		validSpawn := restore.Spawn != nil && catalog.WalkableWithDoors(0, *restore.Spawn, opened)
		if home.Mode == room.Mode && returning || !validSpawn {
			fallback := layout.Camp
			if home.Mode == room.Mode {
				candidate := exploration.Point{X: home.SafePosition.X, Z: home.SafePosition.Z}
				if returning && save.Reviving {
					candidate = exploration.Point{X: save.Position.X, Z: save.Position.Z}
				}
				if catalog.WalkableWithDoors(0, candidate, opened) {
					fallback = candidate
				}
			}
			restore.Spawn, restore.SpawnY = &fallback, 0
		}
	}
	return json.Marshal(restore)
}
