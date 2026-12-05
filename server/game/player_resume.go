package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (s *Service) hasCampaignVitals(room directory.RoomView) bool {
	layout := s.layouts[room.Mode]
	return layout != nil && (layout.Dungeon != nil || layout.SpatialCampaign && room.Personal ||
		layout.Spatial == nil && (room.Personal || s.worldPolicies[room.Mode].EndsWhenVacant()))
}

// SavePlayerActor records only authority-approved actor data. A separate safe
// point survives progress in child maps, private tasks and visitor worlds.
func (s *Service) SavePlayerActor(ctx context.Context, tx *sql.Tx, room directory.RoomView,
	profile characters.Profile, actor netcode.ActorState, _ bool) error {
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
	save, err = readPlayerSave(ctx, tx, profile.AccountID)
	if err != nil {
		return err
	}
	home, err := readMainWorld(ctx, tx, profile.AccountID, room.WorldID)
	if err != nil && !postgres.IsMissing(err) {
		return err
	}
	if home.ID != "" {
		save.WorldID, save.WorldMode, save.SafePosition = home.ID, home.Mode, home.SafePosition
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
			if formation.Dungeon == nil {
				current, err := saveRoomFormation(ctx, tx, profile.AccountID, formation)
				if err != nil || !current {
					return err
				}
			} else {
				active = save.ResumeCharacterID
			}
			if _, questDungeon := s.questDungeon(room.Mode); !questDungeon {
				for _, character := range slices.Sorted(maps.Keys(formation.Health)) {
					if err := saveCharacterHealth(ctx, tx, profile.AccountID, character, formation.Health[character]); err != nil {
						return err
					}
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
		if ownMain && save.questLanding == nil && fighter.GetHealth() > 0 && (layout.Spatial == nil && layout.SafeToReturn(point) ||
			layout.Spatial != nil && layout.SafeToReturnSpatial(spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z})) {
			if _, err := tx.ExecContext(ctx, `UPDATE player_main_worlds SET safe_x=$2,safe_y=$3,safe_z=$4
				WHERE world_id=$1 AND (safe_x,safe_y,safe_z) IS DISTINCT FROM ($2,$3,$4)`, home.ID, actor.X, actor.Y, actor.Z); err != nil {
				return err
			}
		}
	}
	if landing := save.questLanding; landing != nil {
		if !ownPermanent || room.Mode != landing.Mode || room.ID == landing.SourceRoom && actor.MotionRevision <= landing.SourceRevision {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET quest_landing=NULL WHERE account_id=$1`, profile.AccountID); err != nil {
			return err
		}
	}
	if !ownPermanent {
		for _, quest := range s.quests {
			if quest.RoomVariant == room.Mode {
				return nil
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
		if len(raw) == 0 {
			return raw, nil
		}
		saved, err := readGrowthEquipment(ctx, s.Store.DB(), profile, false)
		if err != nil {
			return nil, err
		}
		if len(saved.Growth.Equipment) == 0 {
			return raw, nil
		}
		var current combat.PlayerProfile
		if err := json.Unmarshal(raw, &current); err != nil {
			return nil, err
		}
		template, _ := s.templates.lookup(profile.Template)
		withEquipment, err := s.growth.profile(saved, template)
		if err != nil {
			return nil, err
		}
		current.Attributes = withEquipment.Attributes
		current.RangedDamageBonus = withEquipment.RangedDamageBonus
		current.MeleeDamageBonus = withEquipment.MeleeDamageBonus
		current.ProjectileDamageBonus = withEquipment.ProjectileDamageBonus
		return json.Marshal(current)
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
		if landing := save.questLanding; landing != nil && home.ID == save.WorldID && room.Mode == landing.Mode {
			restore.Spawn = &combat.SpawnPosition{X: landing.Position.X, Z: landing.Position.Z}
			restore.SpawnY = landing.Position.Y
		}
		returning := home.ID == save.WorldID && save.Away
		if layout.Spatial != nil {
			var opened map[string]bool
			if layout.HasSpatialDoors() {
				opened, err = readOpenMechanisms(ctx, s.Store.DB(), room.WorldID, room.Mode)
				if err != nil {
					return nil, err
				}
			}
			var point spatial.Point
			if restore.Spawn != nil {
				point = spatial.Point{X: restore.Spawn.X, Y: restore.SpawnY, Z: restore.Spawn.Z}
			}
			if home.Mode == room.Mode && returning || restore.Spawn == nil || !layout.SpatialLandingClear(point, opened) {
				point = layout.Spatial.Camp
				if candidate := spatial.Point(home.SafePosition); home.Mode == room.Mode && layout.SafeToReturnSpatial(candidate) {
					point = candidate
				}
				restore.Spawn, restore.SpawnY = &combat.SpawnPosition{X: point.X, Z: point.Z}, point.Y
			}
			return json.Marshal(restore)
		}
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
		validSpawn := restore.Spawn != nil && catalog.WalkableWithDoors(0, *restore.Spawn, opened)
		if home.Mode == room.Mode && returning || !validSpawn {
			fallback := layout.Camp
			if home.Mode == room.Mode {
				candidate := exploration.Point{X: home.SafePosition.X, Z: home.SafePosition.Z}
				if catalog.WalkableWithDoors(0, candidate, opened) {
					fallback = candidate
				}
			}
			restore.Spawn, restore.SpawnY = &fallback, 0
		}
	}
	return json.Marshal(restore)
}
