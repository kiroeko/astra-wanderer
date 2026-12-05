package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func (s *Service) formationAdmission(ctx context.Context, db worldStateReader, account string, selected formations.Preset, active string) (combat.FormationAdmission, error) {
	formation := combat.FormationAdmission{ID: selected.ID, Active: active, Members: make([]combat.FormationMember, 0, len(selected.Characters))}
	for _, id := range selected.Characters {
		member, err := s.ownedFormationProfile(ctx, db, account, id)
		if err != nil {
			return combat.FormationAdmission{}, err
		}
		member.Profile.Health, err = readFormationHealth(ctx, db, account, id)
		if err != nil {
			return combat.FormationAdmission{}, err
		}
		formation.Members = append(formation.Members, member)
	}
	return formation, formation.Validate()
}

func (s *Service) ownedFormationProfile(ctx context.Context, db worldStateReader, account, id string) (combat.FormationMember, error) {
	character, err := characters.ReadOwned(ctx, db, account, id)
	if err != nil {
		return combat.FormationMember{}, err
	}
	saved, err := readGrowthEquipment(ctx, db, character, false)
	if err != nil {
		return combat.FormationMember{}, err
	}
	raw, err := encodeCharacterAdmission(character, s.templates, s.growth, saved, "", nil)
	if err != nil {
		return combat.FormationMember{}, err
	}
	member := combat.FormationMember{ID: id, Template: character.Template}
	if err := json.Unmarshal(raw, &member.Profile); err != nil {
		return combat.FormationMember{}, err
	}
	member.Profile.Campaign = true
	return member, nil
}

func readFormationHealth(ctx context.Context, db worldStateReader, account, id string) (*int32, error) {
	var health *int32
	err := db.QueryRowContext(ctx, `SELECT v.health FROM characters c
		LEFT JOIN player_character_vitals v ON v.character_id=c.id WHERE c.account_id=$1 AND c.id=$2`, account, id).Scan(&health)
	if postgres.IsMissing(err) {
		return nil, postgres.ErrNotFound
	}
	return health, err
}

func chooseLivingFighter(formation *combat.FormationAdmission) {
	index := slices.IndexFunc(formation.Members, func(member combat.FormationMember) bool { return member.ID == formation.Active })
	if index < 0 || formation.Members[index].Profile.Health == nil || *formation.Members[index].Profile.Health > 0 {
		return
	}
	for offset := 1; offset < len(formation.Members); offset++ {
		member := formation.Members[(index+offset)%len(formation.Members)]
		if member.Profile.Health == nil || *member.Profile.Health > 0 {
			formation.Active = member.ID
			return
		}
	}
}

// Campaign rooms reserve the protagonist as the stable principal. Character
// control is represented inside the simulation and survives a change of body.
func (s *Service) PrepareFormationAdmission(ctx context.Context, room directory.RoomView, anchor characters.Profile, raw []byte, matchBatch string, prepared json.RawMessage) ([]byte, error) {
	layout := s.layouts[room.Mode]
	home := room.Personal && layout != nil && layout.Home
	if !home && !s.hasCampaignVitals(room) {
		return raw, nil
	}
	// Read the formation, character saves and equipment in the same snapshot.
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
	if home {
		profile.Campaign = true
	}
	if activity, found := s.activity(room.Mode); found && activity.Dungeon != nil {
		switch {
		case room.ParentRoom != "":
			prepared, err = dungeonPartyFormation(ctx, tx, room, anchor)
		case matchBatch != "":
			prepared, err = matchmaking.ConfirmedAdmissionTx(ctx, tx, matchBatch, room.Mode, anchor.AccountID)
			if err == matchmaking.ErrConflict {
				err = postgres.ErrConflict
			}
		}
		if err != nil {
			return nil, err
		}
		return s.prepareDungeonFormation(ctx, tx, activity, anchor.AccountID, profile, prepared)
	}
	selected, err := formations.Read(ctx, tx, anchor.AccountID, "")
	if err != nil {
		return nil, err
	}
	if room.Personal && !home {
		profile.CampaignPrincipal = anchor.ID
		root := layout.Key
		if layout.Parent != "" {
			root = layout.Parent
		}
		policy := s.worldPolicies[root]
		if room.Owner == anchor.AccountID && len(layout.BossRewards) != 0 && policy.Lifetime == WorldPermanent && policy.RecordChanges {
			profile.WorldBossEntry = combat.ResetWorldBossesOnEntry
		}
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
	formation.Revision, err = formations.Revision(ctx, tx, anchor.AccountID)
	if err != nil {
		return nil, err
	}
	if home {
		maximizeFormation(&profile, &formation)
	} else if _, questDungeon := s.questDungeon(room.Mode); questDungeon {
		camp := s.layouts[room.Mode].DungeonSpawn()
		profile.Spawn, profile.SpawnY = &combat.SpawnPosition{X: camp.X, Z: camp.Z}, camp.Y
		profile.Health = nil
		for i := range formation.Members {
			formation.Members[i].Profile.Health = nil
		}
	} else {
		if err := s.restoreDefeatedAdmission(ctx, tx, room, anchor.AccountID, save, &profile, &formation); err != nil {
			return nil, err
		}
		if !locked {
			chooseLivingFighter(&formation)
		}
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
