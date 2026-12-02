package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (s *Service) formationAdmission(ctx context.Context, db worldStateReader, account string, selected Formation, active string) (combat.FormationAdmission, error) {
	formation := combat.FormationAdmission{ID: selected.ID, Active: active, Members: make([]combat.FormationMember, 0, len(selected.Characters))}
	for _, id := range selected.Characters {
		member, err := s.ownedFormationMember(ctx, db, account, id, selected.EquipmentOverrides[id])
		if err != nil {
			return combat.FormationAdmission{}, err
		}
		formation.Members = append(formation.Members, member)
	}
	return formation, formation.Validate()
}

func (s *Service) ownedFormationMember(ctx context.Context, db worldStateReader, account, id string, overrides map[string]string) (combat.FormationMember, error) {
	character, err := characters.ReadOwned(ctx, db, account, id)
	if err != nil {
		return combat.FormationMember{}, err
	}
	raw, err := characterAdmission(character, s.templates, s.growth, "", overrides, nil)
	if err != nil {
		return combat.FormationMember{}, err
	}
	member := combat.FormationMember{ID: id, Template: character.Template}
	if err := json.Unmarshal(raw, &member.Profile); err != nil {
		return combat.FormationMember{}, err
	}
	member.Profile.Campaign = true
	var health int32
	err = db.QueryRowContext(ctx, `SELECT health FROM player_character_vitals WHERE character_id=$1`, id).Scan(&health)
	if err == nil {
		member.Profile.Health = &health
	} else if !postgres.IsMissing(err) {
		return combat.FormationMember{}, err
	}
	return member, nil
}

func chooseLivingFighter(formation *combat.FormationAdmission) {
	index := slices.IndexFunc(formation.Members, func(member combat.FormationMember) bool { return member.ID == formation.Active })
	if index < 0 || formation.Members[index].Profile.Health == nil || *formation.Members[index].Profile.Health > 0 {
		return
	}
	for _, member := range formation.Members {
		if member.Profile.Health == nil || *member.Profile.Health > 0 {
			formation.Active = member.ID
			return
		}
	}
}

// Campaign rooms reserve the protagonist as the stable principal. Character
// control is represented inside the simulation and survives a change of body.
func (s *Service) PrepareFormationAdmission(ctx context.Context, room directory.RoomView, anchor characters.Profile, raw []byte) ([]byte, error) {
	if !s.hasCampaignVitals(room) {
		return raw, nil
	}
	// The formation's equipment references and character saves must come
	// from the same snapshot, including when a slot is being cleared.
	tx, err := s.Store.DB().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	save, err := readPlayerSave(ctx, tx, anchor.AccountID)
	if err != nil {
		return nil, err
	}
	if save.ProtagonistID != anchor.ID {
		return nil, identity.ErrForbidden
	}
	var profile combat.PlayerProfile
	if err := json.Unmarshal(raw, &profile); err != nil {
		return nil, err
	}
	if activity, found := s.activity(room.Mode); found && activity.Dungeon != nil {
		return s.prepareDungeonFormation(ctx, tx, activity, anchor.AccountID, profile)
	}
	selected, err := readFormation(ctx, tx, anchor.AccountID, "")
	if err != nil {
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
	formation, err := s.formationAdmission(ctx, tx, anchor.AccountID, selected, active)
	if err != nil {
		return nil, err
	}
	if !locked {
		chooseLivingFighter(&formation)
	}
	profile.Formation = &formation
	return json.Marshal(profile)
}

func (s *Service) formationPrincipal(ctx context.Context, account, character, mode string, personal bool) (string, error) {
	if !s.hasCampaignVitals(directory.RoomView{CreateRoom: directory.CreateRoom{Mode: mode, Personal: personal}}) {
		return character, nil
	}
	save, err := readPlayerSave(ctx, s.Store.DB(), account)
	return save.ProtagonistID, err
}
