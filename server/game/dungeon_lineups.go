package game

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var errDungeonLineupLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_lineup_locked",
	Message: "this dungeon has no editable lineup slots"}

const dungeonTrialIDPrefix = "trial."

// DungeonSelection is a choice for one admission. An omitted choice uses the
// active world formation. Explicit slots fill the editable positions in order.
type DungeonSelection struct {
	FormationID string        `json:"formation_id,omitempty"`
	Slots       []DungeonSlot `json:"slots"`
	Active      int           `json:"active,omitempty"`
}

type DungeonSlot struct {
	Character string `json:"character_id,omitempty"`
	Trial     string `json:"trial,omitempty"`
}

func (l *DungeonLineup) trial(key string) (DungeonTrial, bool) {
	if l != nil {
		for _, trial := range l.Trials {
			if trial.Key == key {
				return trial, true
			}
		}
	}
	return DungeonTrial{}, false
}

func (l *DungeonLineup) lockedTrial(index int) string {
	if l == nil || index >= len(l.LockedSlots) {
		return ""
	}
	return l.LockedSlots[index]
}

func dungeonSlots(ctx context.Context, db worldStateReader, rule *DungeonLineup, account string, selection *DungeonSelection) ([]DungeonSlot, error) {
	if selection == nil {
		selection = &DungeonSelection{}
	}
	if selection.FormationID != "" && (selection.Slots != nil || !keys.Valid(selection.FormationID, 64)) {
		return nil, postgres.ErrInvalid
	}
	var editable int
	for index := range rule.size() {
		if rule.lockedTrial(index) == "" {
			editable++
		}
	}
	if editable == 0 && (selection.FormationID != "" || len(selection.Slots) != 0) {
		return nil, errDungeonLineupLocked
	}
	picks := selection.Slots
	if picks == nil && editable > 0 {
		formation, err := formations.Read(ctx, db, account, selection.FormationID)
		if err != nil {
			if postgres.IsMissing(err) {
				return nil, postgres.ErrNotFound
			}
			return nil, err
		}
		for _, id := range formation.Characters[:min(len(formation.Characters), editable)] {
			picks = append(picks, DungeonSlot{Character: id})
		}
	}
	if len(picks) > editable {
		return nil, postgres.ErrInvalid
	}
	result := make([]DungeonSlot, 0, rule.size())
	for index := range rule.size() {
		if trial := rule.lockedTrial(index); trial != "" {
			result = append(result, DungeonSlot{Trial: trial})
		} else if len(picks) != 0 {
			result = append(result, picks[0])
			picks = picks[1:]
		}
	}
	return result, nil
}

// CaptureDungeonMatchLineupTx resolves the selection while equipment and
// formation edits are excluded. Matchmaking saves it with the confirmation.
func (s *Service) CaptureDungeonMatchLineupTx(ctx context.Context, tx *sql.Tx, mode, account string, choice json.RawMessage) (json.RawMessage, error) {
	activity, found := s.activity(mode)
	if !found || activity.Dungeon == nil {
		return nil, postgres.ErrNotFound
	}
	var selection *DungeonSelection
	if len(choice) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(choice))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&selection); err != nil {
			return nil, postgres.ErrInvalid
		}
	}
	if err := identity.LockAccounts(ctx, tx, account); err != nil {
		if postgres.IsMissing(err) {
			return nil, identity.ErrForbidden
		}
		return nil, err
	}
	if err := formations.LockSaveTx(ctx, tx, account); err != nil {
		return nil, err
	}
	if !activity.Dungeon.Schedule.Allows(time.Now()) {
		return nil, errDungeonClosed
	}
	return s.captureDungeonFormation(ctx, tx, activity, account, selection)
}

// The caller holds the account and player save locks.
func (s *Service) captureDungeonFormation(ctx context.Context, tx *sql.Tx, activity Activity, account string, selection *DungeonSelection) (json.RawMessage, error) {
	if err := s.checkDungeonMember(ctx, tx, activity, account, time.Now()); err != nil {
		return nil, err
	}
	formation, err := s.resolveDungeonFormation(ctx, tx, activity, account, selection)
	if err != nil {
		return nil, err
	}
	return json.Marshal(formation)
}

func (s *Service) resolveDungeonFormation(ctx context.Context, db worldStateReader, activity Activity, account string, selection *DungeonSelection) (combat.FormationAdmission, error) {
	rule := activity.Dungeon.Lineup
	slots, err := dungeonSlots(ctx, db, rule, account, selection)
	if err != nil {
		return combat.FormationAdmission{}, err
	}
	var active int
	if selection != nil {
		active = selection.Active
	}
	if active < 0 || active >= len(slots) {
		return combat.FormationAdmission{}, postgres.ErrInvalid
	}
	formation := combat.FormationAdmission{ID: activity.Key, Members: make([]combat.FormationMember, 0, len(slots))}
	for i, slot := range slots {
		if (slot.Character == "") == (slot.Trial == "") || slices.Contains(slots[:i], slot) {
			return combat.FormationAdmission{}, postgres.ErrInvalid
		}
		if slot.Trial != "" {
			trial, found := rule.trial(slot.Trial)
			if !found {
				return combat.FormationAdmission{}, postgres.ErrInvalid
			}
			trialProfile, err := trial.profile()
			if err != nil {
				return combat.FormationAdmission{}, err
			}
			formation.Members = append(formation.Members, combat.FormationMember{
				ID: dungeonTrialIDPrefix + trial.Key, Template: trial.Template, Profile: trialProfile, Trial: true,
			})
			continue
		}
		if !keys.Valid(slot.Character, 64) {
			return combat.FormationAdmission{}, postgres.ErrInvalid
		}
		member, err := s.ownedFormationProfile(ctx, db, account, slot.Character)
		if err != nil {
			return combat.FormationAdmission{}, err
		}
		formation.Members = append(formation.Members, member)
	}
	formation.Active = formation.Members[active].ID
	return formation, formation.Validate()
}

func (s *Service) prepareDungeonFormation(ctx context.Context, db dungeonReader, activity Activity, account string,
	profile combat.PlayerProfile, prepared json.RawMessage) ([]byte, error) {
	if err := s.checkDungeonMember(ctx, db, activity, account, time.Now()); err != nil {
		return nil, err
	}
	var formation combat.FormationAdmission
	if prepared == nil {
		var err error
		formation, err = s.resolveDungeonFormation(ctx, db, activity, account, nil)
		if err != nil {
			return nil, err
		}
	} else if err := json.Unmarshal(prepared, &formation); err != nil || formation.ID != activity.Key || formation.Validate() != nil {
		return nil, postgres.ErrConflict
	}
	for i := range formation.Members {
		member := &formation.Members[i]
		if member.Trial {
			continue
		}
		health, err := readFormationHealth(ctx, db, account, member.ID)
		if err != nil {
			return nil, err
		}
		member.Profile.Health = health
	}
	chooseLivingFighter(&formation)
	camp := s.layouts[activity.Key].DungeonSpawn()
	profile.Spawn, profile.SpawnY = &combat.SpawnPosition{X: camp.X, Z: camp.Z}, camp.Y
	profile.Passage, profile.Activity = nil, nil
	profile.Formation = &formation
	return json.Marshal(profile)
}
