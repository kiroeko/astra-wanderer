package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

var errDungeonLineupLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_lineup_locked",
	Message: "cancel readiness before editing the dungeon lineup"}

const dungeonTrialIDPrefix = "trial."

type DungeonSelection struct {
	Slots              []DungeonSlot                `json:"slots"`
	Active             int                          `json:"active"`
	EquipmentOverrides map[string]map[string]string `json:"equipment_overrides,omitempty"`
}

type DungeonSlot struct {
	Character string `json:"character_id,omitempty"`
	Trial     string `json:"trial,omitempty"`
}

func (l *DungeonLineup) fixed() bool { return l != nil && len(l.Fixed) != 0 }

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

func (s *Service) dungeonSelection(ctx context.Context, db worldStateReader, activity Activity, account string) (DungeonSelection, error) {
	var selection DungeonSelection
	rule := activity.Dungeon.Lineup
	if rule.fixed() {
		for _, trial := range rule.Fixed {
			selection.Slots = append(selection.Slots, DungeonSlot{Trial: trial})
		}
		return selection, nil
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT selection FROM dungeon_lineups WHERE account_id=$1 AND activity_key=$2`,
		account, activity.Key).Scan(&raw)
	if !postgres.IsMissing(err) {
		if err != nil {
			return selection, err
		}
		return selection, json.Unmarshal(raw, &selection)
	}
	// A player can start from their world lineup before saving a dungeon draft.
	formation, err := readFormation(ctx, db, account, "")
	if err != nil {
		return selection, err
	}
	for _, id := range formation.Characters[:min(len(formation.Characters), rule.size())] {
		selection.Slots = append(selection.Slots, DungeonSlot{Character: id})
	}
	return selection, nil
}

func (s *Service) validateDungeonSelection(ctx context.Context, db worldStateReader, rule *DungeonLineup, account string, selection DungeonSelection) error {
	if len(selection.Slots) == 0 || len(selection.Slots) > rule.size() || selection.Active < 0 || selection.Active >= len(selection.Slots) {
		return postgres.ErrInvalid
	}
	var seen []DungeonSlot
	var owned []string
	for _, slot := range selection.Slots {
		if (slot.Character == "") == (slot.Trial == "") || slices.Contains(seen, slot) {
			return postgres.ErrInvalid
		}
		seen = append(seen, slot)
		if slot.Trial != "" {
			if _, found := rule.trial(slot.Trial); !found {
				return postgres.ErrInvalid
			}
		} else {
			if !keys.Valid(slot.Character, 64) {
				return postgres.ErrInvalid
			}
			if _, err := characters.ReadOwned(ctx, db, account, slot.Character); err != nil {
				return err
			}
			owned = append(owned, slot.Character)
		}
	}
	return s.validateTeamEquipment(ctx, db, account, owned, selection.EquipmentOverrides)
}

func storeDungeonSelection(ctx context.Context, tx *sql.Tx, activity Activity, account string, selection DungeonSelection) error {
	raw, err := json.Marshal(selection)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO dungeon_lineups(account_id,activity_key,selection)
		VALUES($1,$2,$3::jsonb) ON CONFLICT (account_id,activity_key) DO UPDATE SET selection=EXCLUDED.selection`,
		account, activity.Key, raw)
	return err
}

// CaptureDungeonMatchLineupTx resolves the lineup while equipment and lineup
// edits are excluded. Matchmaking saves it with the confirmation.
func (s *Service) CaptureDungeonMatchLineupTx(ctx context.Context, tx *sql.Tx, mode, account string) (json.RawMessage, error) {
	activity, found := s.activity(mode)
	if !found || activity.Dungeon == nil {
		return nil, postgres.ErrNotFound
	}
	if err := identity.LockAccounts(ctx, tx, account); err != nil {
		if postgres.IsMissing(err) {
			return nil, identity.ErrForbidden
		}
		return nil, err
	}
	return s.captureDungeonFormation(ctx, tx, activity, account)
}

// The caller holds the account lock before taking the save lock.
func (s *Service) captureDungeonFormation(ctx context.Context, tx *sql.Tx, activity Activity, account string) (json.RawMessage, error) {
	if err := lockFormationSave(ctx, tx, account); err != nil {
		return nil, err
	}
	if err := s.checkDungeonMember(ctx, tx, activity, account, time.Now()); err != nil {
		return nil, err
	}
	selection, err := s.dungeonSelection(ctx, tx, activity, account)
	if err != nil {
		return nil, err
	}
	formation, err := s.resolveDungeonFormation(ctx, tx, activity, account, selection)
	if err != nil {
		return nil, err
	}
	if !activity.Dungeon.Lineup.fixed() {
		if err := storeDungeonSelection(ctx, tx, activity, account, selection); err != nil {
			return nil, err
		}
	}
	return json.Marshal(formation)
}

func (s *Service) getDungeonLineup(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	activity, found := s.activity(r.PathValue("activity"))
	if !found || activity.Dungeon == nil {
		return postgres.ErrNotFound
	}
	selection, err := s.dungeonSelection(r.Context(), s.Store.DB(), activity, user.ID)
	return httpjson.OK(w, selection, err)
}

func (s *Service) editDungeonLineup(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	activity, found := s.activity(r.PathValue("activity"))
	if !found || activity.Dungeon == nil {
		return postgres.ErrNotFound
	}
	if activity.Dungeon.Lineup.fixed() {
		return errDungeonLineupLocked
	}
	var selection DungeonSelection
	if err := httpjson.Read(w, r, &selection); err != nil {
		return err
	}
	ctx := r.Context()
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if err := lockFormationUser(ctx, tx, user); err != nil {
			return struct{}{}, err
		}
		frozen, err := matchmaking.AccountReadyTx(ctx, tx, user.ID, activity.Key)
		if err != nil {
			return struct{}{}, err
		}
		if frozen {
			return struct{}{}, errDungeonLineupLocked
		}
		frozen, err = s.dungeonPartyHoldsLineup(ctx, tx, activity.Key, user.ID)
		if err != nil {
			return struct{}{}, err
		}
		if frozen {
			return struct{}{}, errDungeonLineupLocked
		}
		if err := s.validateDungeonSelection(ctx, tx, activity.Dungeon.Lineup, user.ID, selection); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, storeDungeonSelection(ctx, tx, activity, user.ID, selection)
	})
	return httpjson.OK(w, selection, err)
}

func (s *Service) dungeonPartyHoldsLineup(ctx context.Context, tx *sql.Tx, mode, account string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(p.activity_room,'') FROM dungeon_parties p
		JOIN dungeon_party_members m ON m.party_id=p.id
		WHERE m.account_id=$1 AND p.activity_key=$2 AND m.character_id IS NOT NULL
		AND p.ended_at IS NULL AND p.ready_until>clock_timestamp()`, account, mode)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var rooms []string
	for rows.Next() {
		var room string
		if err := rows.Scan(&room); err != nil {
			return false, err
		}
		if room == "" {
			return true, nil
		}
		rooms = append(rooms, room)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, room := range rooms {
		if s.ActivityRooms == nil {
			return true, nil
		}
		alive, err := s.ActivityRooms.ActivityAlive(ctx, room)
		if err != nil || alive {
			return alive, err
		}
	}
	return false, nil
}

func (s *Service) resolveDungeonFormation(ctx context.Context, db worldStateReader, activity Activity, account string, selection DungeonSelection) (combat.FormationAdmission, error) {
	if err := s.validateDungeonSelection(ctx, db, activity.Dungeon.Lineup, account, selection); err != nil {
		return combat.FormationAdmission{}, err
	}
	formation := combat.FormationAdmission{ID: activity.Key}
	for _, slot := range selection.Slots {
		if slot.Trial != "" {
			trial, _ := activity.Dungeon.Lineup.trial(slot.Trial)
			trialProfile, err := trial.profile()
			if err != nil {
				return combat.FormationAdmission{}, err
			}
			formation.Members = append(formation.Members, combat.FormationMember{
				ID: dungeonTrialIDPrefix + trial.Key, Template: trial.Template, Profile: trialProfile,
			})
			continue
		}
		member, err := s.ownedFormationProfile(ctx, db, account, slot.Character, selection.EquipmentOverrides[slot.Character])
		if err != nil {
			return combat.FormationAdmission{}, err
		}
		formation.Members = append(formation.Members, member)
	}
	formation.Active = formation.Members[selection.Active].ID
	return formation, formation.Validate()
}

func (s *Service) prepareDungeonFormation(ctx context.Context, db dungeonReader, activity Activity, account string,
	profile combat.PlayerProfile, prepared json.RawMessage) ([]byte, error) {
	if err := s.checkDungeonMember(ctx, db, activity, account, time.Now()); err != nil {
		return nil, err
	}
	var formation combat.FormationAdmission
	if prepared == nil {
		selection, err := s.dungeonSelection(ctx, db, activity, account)
		if err != nil {
			return nil, err
		}
		formation, err = s.resolveDungeonFormation(ctx, db, activity, account, selection)
		if err != nil {
			return nil, err
		}
	} else if err := json.Unmarshal(prepared, &formation); err != nil || formation.ID != activity.Key || formation.Validate() != nil {
		return nil, postgres.ErrConflict
	}
	for i := range formation.Members {
		member := &formation.Members[i]
		if strings.HasPrefix(member.ID, dungeonTrialIDPrefix) {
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
