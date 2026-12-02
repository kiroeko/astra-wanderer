package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

var errFormationInCombat = &httpapi.HTTPError{Status: http.StatusConflict, Code: "formation_locked",
	Message: "the formation cannot be changed during this activity"}

func (s *Service) registerFormations(routes GameplayRoutes) {
	const base = "/v1/player-save/formations"
	routes.Protect("GET "+base, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		result, err := readFormations(r.Context(), s.Store.DB(), user.ID)
		return httpjson.OK(w, result, err)
	})
	routes.Protect("POST "+base, s.saveFormation)
	routes.Protect("PUT "+base+"/{formation}", s.saveFormation)
	routes.Protect("DELETE "+base+"/{formation}", s.deleteFormation)
	routes.Protect("PUT "+base+"/{formation}/active", s.selectSavedFormation)
	routes.ProtectRoom("PUT /v1/rooms/{room}/formation", s.applyRoomFormation)
}

func lockFormationUser(ctx context.Context, tx *sql.Tx, user identity.Identity) error {
	if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
		return err
	}
	if err := identity.LockGameSession(ctx, tx, user); err != nil {
		return err
	}
	return lockFormationSave(ctx, tx, user.ID)
}

func (s *Service) saveFormation(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Name               string                       `json:"name"`
		Characters         []string                     `json:"character_ids"`
		EquipmentOverrides map[string]map[string]string `json:"equipment_overrides"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return err
	}
	draft := Formation{ID: r.PathValue("formation"), Name: input.Name, Characters: input.Characters, EquipmentOverrides: input.EquipmentOverrides}
	if draft.ID != "" && !keys.Valid(draft.ID, 64) || validateFormation(draft) != nil {
		return postgres.ErrInvalid
	}
	ctx := r.Context()
	result, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (Formation, error) {
		if err := lockFormationUser(ctx, tx, user); err != nil {
			return Formation{}, err
		}
		if err := s.validateTeamEquipment(ctx, tx, user.ID, draft.Characters, draft.EquipmentOverrides); err != nil {
			return Formation{}, err
		}
		if draft.ID != "" {
			current, err := readFormation(ctx, tx, user.ID, draft.ID)
			if err != nil {
				return Formation{}, err
			}
			sameEquipment := maps.EqualFunc(current.EquipmentOverrides, draft.EquipmentOverrides,
				func(left, right map[string]string) bool { return maps.Equal(left, right) })
			if !slices.Equal(current.Characters, draft.Characters) || !sameEquipment {
				if s.HasFormationSeat != nil {
					held, err := s.HasFormationSeat(ctx, tx, user.ID)
					if err != nil {
						return Formation{}, err
					}
					if held {
						return Formation{}, errFormationInCombat
					}
				}
				save, err := readPlayerSave(ctx, tx, user.ID)
				if err != nil {
					return Formation{}, err
				}
				saved, err := writeFormation(ctx, tx, user.ID, draft)
				if err != nil {
					return Formation{}, err
				}
				if saved.Active {
					return saved, s.selectCampaignFormation(ctx, tx, user.ID, saved, save)
				}
				return saved, nil
			}
		}
		return writeFormation(ctx, tx, user.ID, draft)
	})
	return httpjson.OK(w, result, err)
}

func (s *Service) deleteFormation(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	id, ctx := r.PathValue("formation"), r.Context()
	if !keys.Valid(id, 64) {
		return postgres.ErrInvalid
	}
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if err := lockFormationUser(ctx, tx, user); err != nil {
			return struct{}{}, err
		}
		if s.HasFormationSeat != nil {
			active, err := s.HasFormationSeat(ctx, tx, user.ID)
			if err != nil || active {
				if err == nil {
					err = errFormationInCombat
				}
				return struct{}{}, err
			}
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM player_formations WHERE account_id=$1 AND id=$2 AND NOT active`, user.ID, id)
		return struct{}{}, postgres.ChangedRevision(result, err)
	})
	return httpjson.NoContent(w, err)
}

func (s *Service) selectSavedFormation(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	id, ctx := r.PathValue("formation"), r.Context()
	if !keys.Valid(id, 64) {
		return postgres.ErrInvalid
	}
	result, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (Formation, error) {
		if err := lockFormationUser(ctx, tx, user); err != nil {
			return Formation{}, err
		}
		if s.HasFormationSeat != nil {
			active, err := s.HasFormationSeat(ctx, tx, user.ID)
			if err != nil {
				return Formation{}, err
			}
			if active {
				return Formation{}, errFormationInCombat
			}
		}
		formation, err := readFormation(ctx, tx, user.ID, id)
		if postgres.IsMissing(err) {
			return Formation{}, postgres.ErrNotFound
		}
		if err != nil {
			return Formation{}, err
		}
		save, err := readPlayerSave(ctx, tx, user.ID)
		if err != nil {
			return Formation{}, err
		}
		formation.Active = true
		return formation, s.selectCampaignFormation(ctx, tx, user.ID, formation, save)
	})
	return httpjson.OK(w, result, err)
}

func (s *Service) applyRoomFormation(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Seat      string `json:"character_id"`
		Formation string `json:"formation_id"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Seat, 64) || !keys.Valid(input.Formation, 64) {
		return postgres.ErrInvalid
	}
	if s.SignalRoom == nil || s.Exploration == nil {
		return postgres.ErrNotFound
	}
	ctx := r.Context()
	var selected Formation
	err := s.Exploration.WithMember(r.PathValue("room"), user, input.Seat, func(seat ExplorationSeat) error {
		member := seat.Observation()
		if !member.HasActor || member.Actor.ControlledBy == 0 {
			return errFormationInCombat
		}
		admission, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (combat.FormationAdmission, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return combat.FormationAdmission{}, err
			}
			var err error
			selected, err = readFormation(ctx, tx, user.ID, input.Formation)
			if err != nil {
				return combat.FormationAdmission{}, err
			}
			active := formationLead(selected, combat.ReadView(member.Actor).GetCharacterId())
			return s.formationAdmission(ctx, tx, user.ID, selected, active)
		})
		if err != nil {
			return err
		}
		payload, err := json.Marshal(combat.FormationEdit{Seat: member.Actor.ControlledBy, Formation: admission})
		if err != nil {
			return err
		}
		_, err = s.SignalRoom(ctx, member.ID, combat.EditFormationSignal, payload)
		if errors.Is(err, netcode.ErrSignalRejected) || errors.Is(err, netcode.ErrSignalUnsupported) {
			return errFormationInCombat
		}
		selected.Active = err == nil
		return err
	})
	return httpjson.OK(w, selected, err)
}

func formationLead(formation Formation, current string) string {
	if slices.Contains(formation.Characters, current) {
		return current
	}
	return formation.Characters[0]
}

func (s *Service) selectCampaignFormation(ctx context.Context, tx *sql.Tx, account string, formation Formation, save PlayerSave) error {
	lead := formationLead(formation, save.ResumeCharacterID)
	if !slices.Contains(formation.Characters, save.ProtagonistID) {
		cursors, err := readQuestCursors(ctx, tx, account)
		if err != nil {
			return err
		}
		for _, quest := range s.quests {
			if quest.Required && !cursors[quest.Key].Completed {
				return errQuestActivity
			}
		}
	}
	if !save.Away && lead != save.ResumeCharacterID {
		if err := worlds.WritePersonalPosition(ctx, tx, save.WorldID, lead, save.ResumeMap, save.Position); err != nil {
			return err
		}
	}
	return selectFormation(ctx, tx, account, formation.ID, lead)
}
