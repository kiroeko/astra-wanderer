package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (s *Service) hasCampaignVitals(room directory.RoomView) bool {
	layout := s.layouts[room.Mode]
	return layout != nil && !layout.Home && (layout.Dungeon != nil || (layout.SpatialCampaign || layout.Spatial == nil) &&
		(room.Personal || s.worldPolicies[room.Mode].EndsWhenVacant()))
}

// SavePlayerActor records only authority-approved actor data. A separate safe
// point survives progress in child maps, private tasks and visitor worlds.
func (s *Service) SavePlayerActor(ctx context.Context, tx *sql.Tx, room directory.RoomView,
	profile characters.Profile, actor netcode.ActorState, departing bool) error {
	layout := s.layouts[room.Mode]
	if layout != nil && layout.Home {
		if departing || !room.Personal {
			return nil
		}
		if err := admission.MarkVisitEnteredTx(ctx, tx, room.WorldID, room.ID, profile.ID, room.Mode); err != nil {
			return err
		}
		if err := recordWorldVisitArrival(ctx, tx, profile.AccountID, room.WorldID, room.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE player_saves SET home_landing=NULL WHERE account_id=$1
			AND home_landing->>'world'=$2`, profile.AccountID, room.WorldID)
		return err
	}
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
	home, err := readMainWorld(ctx, tx, room.Owner, room.WorldID)
	if err != nil && !postgres.IsMissing(err) {
		return err
	}
	if home.ID != "" && room.Owner == profile.AccountID {
		save.WorldID, save.WorldMode, save.SafePosition = home.ID, home.Mode, home.SafePosition
		save.SafeMap = home.SafeMap
	}
	permanent := room.Personal && layout != nil && !layout.Home && home.ID != "" && (room.Mode == home.Mode || layout.Parent == home.Mode)
	ownPermanent := permanent && room.Owner == profile.AccountID
	if permanent {
		if !departing {
			if err := admission.MarkVisitEnteredTx(ctx, tx, home.ID, room.ID, profile.ID, room.Mode); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM player_revival_passages
				WHERE character_id=$1 AND grant_data->'room'->>'id'=$2`, profile.ID, room.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE dungeon_returns SET completed_at=statement_timestamp(),next_attempt=NULL
				WHERE character_id=$1 AND world_id=$2 AND target_room=$3 AND completed_at IS NULL`, profile.ID, room.WorldID, room.ID); err != nil {
				return err
			}
			if err := recordWorldVisitArrival(ctx, tx, profile.AccountID, home.ID, room.ID); err != nil {
				return err
			}
		}
	}
	resumeMap := save.WorldMode
	if ownPermanent {
		resumeMap = room.Mode
	}
	point := exploration.Point{X: actor.X, Z: actor.Z}
	fighter := combat.ReadView(actor)
	active := save.ResumeCharacterID
	var formation combat.FormationProgress
	if s.hasCampaignVitals(room) && fighter.GetMaxHealth() > 0 {
		active = profile.ID
		if len(actor.SeatData) != 0 {
			if err := json.Unmarshal(actor.SeatData, &formation); err != nil {
				return err
			}
			active = formation.Active
			if !slices.Contains(formation.Slots, active) || fighter.GetCharacterId() != active {
				return postgres.ErrConflict
			}
			if formation.Dungeon == nil {
				current, err := formations.ApplyRoomTx(ctx, tx, profile.AccountID, formation)
				if err != nil || !current {
					return err
				}
			} else {
				active = save.ResumeCharacterID
			}
			if _, questDungeon := s.questDungeon(room.Mode); !questDungeon {
				for _, character := range slices.Sorted(maps.Keys(formation.Health)) {
					health := formation.Health[character]
					if formation.Accident != "" && character == formation.Active {
						health = combat.AccidentRecoveryHealth(fighter.GetMaxHealth())
					}
					if err := saveCharacterHealth(ctx, tx, profile.AccountID, character, health); err != nil {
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
		if permanent && save.questLanding == nil && fighter.GetHealth() > 0 && !formation.Threatened {
			position := worlds.PersonalPosition{X: point.X, Y: actor.Y, Z: point.Z}
			knownSafe := formation.ID != "" || layout.Spatial == nil && layout.SafeToReturn(point) ||
				layout.Spatial != nil && layout.SafeToReturnSpatial(spatial.Point(position))
			if knownSafe {
				clear, err := s.worldLandingClear(ctx, tx, home.ID, room.Mode, position)
				if err != nil {
					return err
				}
				if clear {
					if err := writeWorldSafePoint(ctx, tx, home.ID, profile.AccountID, room.Mode, position); err != nil {
						return err
					}
				}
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
	away := !ownPermanent || departing && formation.BossEncounter
	dungeonRoom := ""
	if activity, found := s.activity(room.Mode); !room.Personal && found && activity.Dungeon != nil {
		dungeonRoom = room.ID
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_saves SET resume_character_id=$2::varchar,away=$3,world_id=$4::varchar,
		resume_map_key=$5::varchar,dungeon_room=$6::varchar,home_landing=CASE WHEN $7 THEN NULL ELSE home_landing END
		WHERE account_id=$1 AND ((resume_character_id,away,world_id,resume_map_key,dungeon_room)
			IS DISTINCT FROM ($2::varchar,$3,$4::varchar,$5::varchar,$6::varchar) OR ($7 AND home_landing IS NOT NULL))`,
		profile.AccountID, active, away, save.WorldID, resumeMap, dungeonRoom, ownPermanent)
	return err
}

func recordWorldVisitArrival(ctx context.Context, tx *sql.Tx, account, world, room string) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET arrived=TRUE WHERE account_id=$1
		AND target_world=$2 AND target_room=$3 AND NOT arrived`, account, world, room)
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
		clear := false
		if restore.Spawn != nil {
			position := worlds.PersonalPosition{X: restore.Spawn.X, Y: restore.SpawnY, Z: restore.Spawn.Z}
			clear, err = s.worldLandingClear(ctx, s.Store.DB(), room.WorldID, room.Mode, position)
			if err != nil {
				return nil, err
			}
		}
		returning := home.ID == save.WorldID && (save.Away || save.ResumeMap != room.Mode) && save.questLanding == nil
		if !clear || returning {
			landing, err := s.personalSafeLanding(ctx, s.Store.DB(), home.ID, room.Owner, profile.AccountID)
			if err != nil {
				return nil, err
			}
			if landing.Mode == room.Mode {
				restore.Spawn = &combat.SpawnPosition{X: landing.Position.X, Z: landing.Position.Z}
				restore.SpawnY = landing.Position.Y
			} else if !clear {
				start := mapStart(layout)
				restore.Spawn = &combat.SpawnPosition{X: start.X, Z: start.Z}
				restore.SpawnY = start.Y
			}
		}
	}
	return json.Marshal(restore)
}
