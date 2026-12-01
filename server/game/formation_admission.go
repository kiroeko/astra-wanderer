package game

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (s *Service) formationAdmission(ctx context.Context, account string, selected Formation, active string) (combat.FormationAdmission, error) {
	db := s.Store.DB()
	formation := combat.FormationAdmission{ID: selected.ID, Active: active, Members: make([]combat.FormationMember, 0, len(selected.Characters))}
	for _, id := range selected.Characters {
		character, err := characters.ReadOwned(ctx, db, account, id)
		if err != nil {
			return combat.FormationAdmission{}, err
		}
		raw, err := characterAdmission(character, s.templates, s.growth, "", selected.EquipmentPresets[id], nil)
		if err != nil {
			return combat.FormationAdmission{}, err
		}
		member := combat.FormationMember{ID: id, Template: character.Template}
		if err := json.Unmarshal(raw, &member.Profile); err != nil {
			return combat.FormationAdmission{}, err
		}
		member.Profile.Campaign = true
		var health int32
		err = db.QueryRowContext(ctx, `SELECT health FROM player_character_vitals WHERE character_id=$1`, id).Scan(&health)
		if err == nil {
			member.Profile.Health = &health
		} else if !postgres.IsMissing(err) {
			return combat.FormationAdmission{}, err
		}
		formation.Members = append(formation.Members, member)
	}
	return formation, formation.Validate()
}

// Campaign rooms reserve the protagonist as the stable principal. Character
// control is represented inside the simulation and survives a change of body.
func (s *Service) PrepareFormationAdmission(ctx context.Context, room directory.RoomView, anchor characters.Profile, raw []byte) ([]byte, error) {
	if !s.hasCampaignVitals(room) {
		return raw, nil
	}
	db := s.Store.DB()
	save, err := readPlayerSave(ctx, db, anchor.AccountID)
	if err != nil {
		return nil, err
	}
	if save.ProtagonistID != anchor.ID {
		return nil, identity.ErrForbidden
	}
	selected, err := readFormation(ctx, db, anchor.AccountID, "")
	if err != nil {
		return nil, err
	}
	var profile combat.PlayerProfile
	if err := json.Unmarshal(raw, &profile); err != nil {
		return nil, err
	}
	if room.Personal && room.Owner == anchor.AccountID && len(s.layouts[room.Mode].RevivalPoints) != 0 {
		profile.BeaconPrincipal = anchor.ID
	}
	active := save.ResumeCharacterID
	if !slices.Contains(selected.Characters, active) {
		active = selected.Characters[0]
	}
	locked := profile.Activity != nil && profile.Activity.LockCharacterSwitch
	if locked && slices.Contains(selected.Characters, anchor.ID) {
		active = anchor.ID
	}
	formation, err := s.formationAdmission(ctx, anchor.AccountID, selected, active)
	if err != nil {
		return nil, err
	}
	if !locked {
		index := slices.IndexFunc(formation.Members, func(member combat.FormationMember) bool { return member.ID == active })
		if current := formation.Members[index].Profile.Health; current != nil && *current == 0 {
			for _, member := range formation.Members {
				if member.Profile.Health == nil || *member.Profile.Health > 0 {
					formation.Active = member.ID
					break
				}
			}
		}
	}
	profile.Formation = &formation
	return json.Marshal(profile)
}

func (s *Service) formationPrincipal(ctx context.Context, account, character, mode string, personal bool) (string, error) {
	layout := s.layouts[mode]
	if layout == nil || layout.Spatial != nil || !personal && !s.worldPolicies[mode].EndsWhenVacant() {
		return character, nil
	}
	save, err := readPlayerSave(ctx, s.Store.DB(), account)
	return save.ProtagonistID, err
}
