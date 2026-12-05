package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

var errFormationPublication = &httpapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "formation_publication_pending",
	Message: "the formation was saved and is being applied to the room"}

func (s *Service) savedFormations() formations.Service {
	return formations.New(s.Store.DB(), s.HasFormationSeat, func(ctx context.Context, tx *sql.Tx, account string, preset formations.Preset) error {
		save, err := readPlayerSave(ctx, tx, account)
		if err != nil {
			return err
		}
		return s.selectCampaignFormation(ctx, tx, account, preset, save)
	})
}

func (s *Service) registerFormations(routes GameplayRoutes) {
	s.savedFormations().RegisterRoutes(routes.Protect)
	routes.ProtectRoom("PUT /v1/rooms/{room}/formation", s.applyRoomFormation)
}

func (s *Service) applyRoomFormation(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Seat       string   `json:"character_id"`
		Formation  string   `json:"formation_id"`
		Characters []string `json:"character_ids,omitempty"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Seat, 64) || !keys.Valid(input.Formation, 64) {
		return postgres.ErrInvalid
	}
	if s.SignalRoom == nil || s.Exploration == nil {
		return postgres.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	var selected formations.Preset
	err := s.Exploration.WithMemberTransition(ctx, r.PathValue("room"), user, input.Seat, func(seat ExplorationSeat) error {
		member := seat.Observation()
		if !member.HasActor || member.Actor.ControlledBy == 0 {
			return formations.ErrLocked
		}
		var projection formations.RoomProjection
		edit := combat.FormationEdit{Phase: combat.FormationPrepare, Seat: member.Actor.ControlledBy, Token: rand.Text()}
		var preparing bool
		var err error
		selected, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (formations.Preset, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return formations.Preset{}, err
			}
			if err := formations.LockSaveTx(ctx, tx, user.ID); err != nil {
				return formations.Preset{}, err
			}
			if err := s.syncFormationProjection(ctx, tx, member.ID, user.ID); err != nil {
				return formations.Preset{}, err
			}
			selected, err := formations.Read(ctx, tx, user.ID, input.Formation)
			if err != nil {
				return formations.Preset{}, err
			}
			if input.Characters != nil {
				selected.Characters = input.Characters
			}
			if err := formations.Validate(selected); err != nil {
				return formations.Preset{}, err
			}
			save, err := readPlayerSave(ctx, tx, user.ID)
			if err != nil {
				return formations.Preset{}, err
			}
			if err := s.checkCampaignFormation(ctx, tx, user.ID, selected, save.ProtagonistID); err != nil {
				return formations.Preset{}, err
			}
			active := formationLead(selected, combat.ReadView(member.Actor).GetCharacterId())
			admission, err := s.formationAdmission(ctx, tx, user.ID, selected, active)
			if err != nil {
				return formations.Preset{}, err
			}
			admission.Revision, err = formations.ReserveRevisionTx(ctx, tx)
			if err != nil {
				return formations.Preset{}, err
			}
			edit.Formation, preparing = admission, true
			result, err := s.signalFormationEdit(ctx, member.ID, edit)
			if errors.Is(err, netcode.ErrSignalRejected) || errors.Is(err, netcode.ErrSignalUnsupported) {
				return formations.Preset{}, formations.ErrLocked
			}
			if err != nil {
				return formations.Preset{}, err
			}
			edit.Phase, edit.Formation.Active = combat.FormationApply, string(result)
			if err := formations.CommitRoomEditTx(ctx, tx, user.ID, selected, edit.Formation.Active, admission.Revision); err != nil {
				return formations.Preset{}, err
			}
			projection, err = formations.QueueProjectionTx(ctx, tx, member.ID, user.ID, admission.Revision, combat.EditFormationSignal, edit)
			selected.Active = true
			return selected, err
		})
		apply, finish := context.WithTimeout(context.WithoutCancel(ctx), 1500*time.Millisecond)
		defer finish()
		if err != nil {
			if preparing {
				_, _ = s.signalFormationEdit(apply, member.ID, combat.FormationEdit{Phase: combat.FormationRelease, Seat: edit.Seat, Token: edit.Token})
			}
			return err
		}
		if err := s.applyFormationProjection(apply, s.Store.DB(), projection); err != nil {
			return errFormationPublication
		}
		return nil
	})
	return httpjson.OK(w, selected, err)
}

func (s *Service) signalFormationEdit(ctx context.Context, room string, edit combat.FormationEdit) ([]byte, error) {
	payload, err := json.Marshal(edit)
	if err != nil {
		return nil, err
	}
	return s.SignalRoom(ctx, room, combat.EditFormationSignal, payload)
}

func formationLead(formation formations.Preset, current string) string {
	if slices.Contains(formation.Characters, current) {
		return current
	}
	return formation.Characters[0]
}

func (s *Service) selectCampaignFormation(ctx context.Context, tx *sql.Tx, account string, formation formations.Preset, save PlayerSave) error {
	if err := s.checkCampaignFormation(ctx, tx, account, formation, save.ProtagonistID); err != nil {
		return err
	}
	lead := formationLead(formation, save.ResumeCharacterID)
	if !save.Away && lead != save.ResumeCharacterID {
		if err := worlds.WritePersonalPosition(ctx, tx, save.WorldID, lead, save.ResumeMap, save.Position); err != nil {
			return err
		}
	}
	return formations.ActivateTx(ctx, tx, account, formation.ID, lead)
}

func (s *Service) checkCampaignFormation(ctx context.Context, tx *sql.Tx, account string, formation formations.Preset, protagonist string) error {
	if len(formation.Characters) == 0 {
		return formations.ErrEmpty
	}
	if !slices.Contains(formation.Characters, protagonist) {
		cursors, err := quests.ReadCursors(ctx, tx, account)
		if err != nil {
			return err
		}
		for _, quest := range s.quests {
			if quest.Required && !cursors[quest.Key].Completed {
				return errQuestActivity
			}
		}
	}
	return nil
}
