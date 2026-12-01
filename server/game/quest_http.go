package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var errQuestActivity = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "quest_activity_restricted",
	Message: "the current quest requires staying in its activity"}

var errQuestObjective = &httpapi.HTTPError{Status: http.StatusConflict, Code: "quest_objective_unmet",
	Message: "the current quest objective has not been reached"}

func (s *Service) playerSaveView(ctx context.Context, account string) (PlayerSave, error) {
	save, err := readPlayerSave(ctx, s.Store.DB(), account)
	if err != nil {
		return PlayerSave{}, err
	}
	cursors, err := readQuestCursors(ctx, s.Store.DB(), account)
	if err != nil {
		return PlayerSave{}, err
	}
	for _, quest := range s.quests {
		cursor := cursors[quest.Key]
		if !cursor.Entered && (!quest.Required || cursor.Completed) {
			continue
		}
		view, err := quest.view(cursor)
		if err != nil {
			return PlayerSave{}, err
		}
		if quest.Required && !cursor.Completed {
			if !cursor.Entered {
				return PlayerSave{}, postgres.ErrConflict
			}
			save.RequiredQuest = &view
		} else if cursor.Entered {
			save.ActiveQuests = append(save.ActiveQuests, view)
		}
		if cursor.Playing && quest.Kind == "main" && view.Current != nil {
			step := view.Current
			save.Dialogue = &QuestDialogue{Quest: quest.Key, Step: step.Key, Mode: step.Mode, Scene: step.Scene, Node: step.Dialogue}
		}
	}
	return save, nil
}

func (s *Service) registerQuests(routes GameplayRoutes) {
	routes.Protect("GET /v1/quests", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		cursors, err := readQuestCursors(r.Context(), s.Store.DB(), user.ID)
		if err != nil {
			return err
		}
		views := make([]QuestView, 0, len(s.quests))
		for _, quest := range s.quests {
			view, err := quest.view(cursors[quest.Key])
			if err != nil {
				return err
			}
			views = append(views, view)
		}
		return httpjson.OK(w, views, nil)
	})
	routes.Protect("PUT /v1/quests/{quest}", s.changeQuestAcceptance)
	routes.Protect("DELETE /v1/quests/{quest}", s.changeQuestAcceptance)
	routes.Protect("POST /v1/quests/{quest}/enter-world", s.enterQuestWorld)
	const base = "/v1/rooms/{room}/quests/{quest}"
	routes.ProtectRoom("PUT "+base+"/participation", s.roomQuestAction(enterQuest))
	routes.ProtectRoom("DELETE "+base+"/participation", s.roomQuestAction(exitQuest))
	routes.ProtectRoom("PUT "+base+"/steps/{step}/dialogue", s.roomQuestAction(startQuestDialogue))
	routes.ProtectRoom("PUT "+base+"/steps/{step}/complete", s.roomQuestAction(completeQuestStep))
}

type questAction uint8

const (
	enterQuest questAction = iota
	exitQuest
	startQuestDialogue
	completeQuestStep
)

func (s *Service) roomQuestAction(action questAction) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		return s.changeRoomQuest(w, r, user, action)
	}
}

func (s *Service) changeQuestAcceptance(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	quest, found := s.quests.find(r.PathValue("quest"))
	if !found {
		return postgres.ErrNotFound
	}
	ctx := r.Context()
	view, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (QuestView, error) {
		if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
			return QuestView{}, err
		}
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return QuestView{}, err
		}
		cursors, err := readQuestCursors(ctx, tx, user.ID)
		if err != nil {
			return QuestView{}, err
		}
		cursor := cursors[quest.Key]
		if r.Method == http.MethodDelete {
			if !quest.Abandonable || cursor.Completed {
				return QuestView{}, identity.ErrForbidden
			}
			if cursor.Entered {
				return QuestView{}, postgres.ErrConflict
			}
			if err := retireQuestWorld(ctx, tx, user.ID, cursor); err != nil {
				return QuestView{}, err
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM player_quests WHERE account_id=$1 AND quest_key=$2`, user.ID, quest.Key)
			return QuestView{QuestDefinition: quest, Status: "available"}, err
		}
		if cursor.Key == "" {
			if quest.entryTrigger() == questEnterOnAccept {
				if quest.RoomVariant == "" && quest.restrictsActivity() {
					return QuestView{}, errQuestEntry
				}
				if active, entered := s.quests.entered(cursors); entered && (active.Required || quest.restrictsActivity()) {
					return QuestView{}, errQuestActivity
				}
			}
			if err := acceptQuest(ctx, tx, user.ID, quest); err != nil {
				return QuestView{}, err
			}
			cursor = questCursor{Key: quest.Key, Step: quest.Steps[0].Key}
			if quest.entryTrigger() == questEnterOnAccept {
				if err := setQuestParticipation(ctx, tx, user.ID, quest.Key, true); err != nil {
					return QuestView{}, err
				}
				cursor.Entered, cursor.EntryAuthorized = true, true
			}
		}
		return quest.view(cursor)
	})
	return httpjson.OK(w, view, err)
}

func (s *Service) changeRoomQuest(w http.ResponseWriter, r *http.Request, user identity.Identity, action questAction) error {
	quest, found := s.quests.find(r.PathValue("quest"))
	if !found {
		return postgres.ErrNotFound
	}
	var input struct {
		Character   string `json:"character_id"`
		Interaction string `json:"interaction_key,omitempty"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) ||
		input.Interaction != "" && (action != enterQuest || !keys.Valid(input.Interaction, 64)) {
		return httpjson.ErrInvalid
	}
	ctx := r.Context()
	var view QuestView
	err := s.Exploration.WithMember(r.PathValue("room"), user, input.Character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		if !member.HasActor {
			return errQuestObjective
		}
		var policy combat.ActivityPolicy
		var err error
		view, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (QuestView, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return QuestView{}, err
			}
			cursors, err := readQuestCursors(ctx, tx, user.ID)
			if err != nil {
				return QuestView{}, err
			}
			cursor := cursors[quest.Key]
			if cursor.Key == "" {
				if action != enterQuest || quest.entryTrigger() == questEnterManual {
					return QuestView{}, postgres.ErrNotFound
				}
				if err := acceptQuest(ctx, tx, user.ID, quest); err != nil {
					return QuestView{}, err
				}
				cursor = questCursor{Key: quest.Key, Step: quest.Steps[0].Key}
			}
			// A delayed combat result may update this objective concurrently.
			if err := tx.QueryRowContext(ctx, `SELECT objective_count FROM player_quests
				WHERE account_id=$1 AND quest_key=$2 FOR UPDATE`, user.ID, quest.Key).Scan(&cursor.Count); err != nil {
				return QuestView{}, err
			}
			entered, active := s.quests.entered(cursors)
			if active && entered.Key != quest.Key && (entered.Required || quest.restrictsActivity()) {
				return QuestView{}, errQuestActivity
			}
			if action == startQuestDialogue {
				for key, other := range cursors {
					if key != quest.Key && other.Playing {
						return QuestView{}, postgres.ErrConflict
					}
				}
			}
			updated, err := s.advanceQuest(ctx, tx, user.ID, r.PathValue("step"), action, member, quest, cursor, input.Interaction)
			if err != nil {
				return QuestView{}, err
			}
			if quest.Area != nil && cursor.Entered != updated.Entered {
				if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET quest_revision=quest_revision+1 WHERE account_id=$1`, user.ID); err != nil {
					return QuestView{}, err
				}
			}
			if quest.Area != nil {
				if err := tx.QueryRowContext(ctx, `SELECT quest_revision FROM player_saves WHERE account_id=$1`, user.ID).Scan(&policy.Revision); err != nil {
					return QuestView{}, err
				}
				if updated.Entered {
					policy.Bounds = quest.Area.motionBounds()
					policy.LockCharacterSwitch = quest.Required
				}
			}
			return quest.view(updated)
		})
		if err != nil {
			return err
		}
		if quest.RoomVariant == member.Mode && view.Status != "entered" && s.CloseQuestRoom != nil {
			err := s.CloseQuestRoom(ctx, member.ID, user.ID)
			if errors.Is(err, postgres.ErrNotFound) {
				return nil
			}
			return err
		}
		if quest.Area == nil || s.SignalRoom == nil {
			return nil
		}
		payload, err := json.Marshal(combat.ActivityUpdate{Actor: member.Actor.ID, Policy: policy})
		if err != nil {
			return err
		}
		_, err = s.SignalRoom(ctx, member.ID, combat.ActivitySignal, payload)
		return err
	})
	return httpjson.OK(w, view, err)
}

func (s *Service) advanceQuest(ctx context.Context, tx *sql.Tx, account, step string, action questAction,
	member RoomObservation, quest QuestDefinition, cursor questCursor, interaction string) (questCursor, error) {
	updated, err := applyQuestAction(ctx, tx, account, step, action, member, quest, cursor, interaction)
	if err != nil {
		return questCursor{}, err
	}
	if !cursor.Completed && updated.Completed {
		if err := s.finishQuestWorldUnlocks(ctx, tx, account, quest); err != nil {
			return questCursor{}, err
		}
	}
	if action == exitQuest || updated.Completed {
		if err := retireQuestWorld(ctx, tx, account, cursor); err != nil {
			return questCursor{}, err
		}
		updated.WorldID = ""
	}
	return updated, nil
}

func applyQuestAction(ctx context.Context, tx *sql.Tx, account, requestedStep string, action questAction,
	member RoomObservation, quest QuestDefinition, cursor questCursor, interaction string) (questCursor, error) {
	if action == enterQuest || action == exitQuest {
		return changeQuestParticipation(ctx, tx, account, member, quest, cursor, action == enterQuest, interaction)
	}
	index, current := quest.stepIndex(requestedStep), quest.stepIndex(cursor.Step)
	if index < 0 || current < 0 {
		return questCursor{}, postgres.ErrNotFound
	}
	if cursor.Completed || index < current {
		return cursor, nil
	}
	if !cursor.Entered || index != current {
		return questCursor{}, postgres.ErrConflict
	}
	step := quest.Steps[current]
	if err := checkQuestPosition(member, quest, step); err != nil {
		return questCursor{}, err
	}
	if action == startQuestDialogue {
		if step.Dialogue == "" {
			return questCursor{}, httpjson.ErrInvalid
		}
		cursor.Playing = true
	} else {
		if step.Reach != nil {
			dx := int64(member.Actor.X) - int64(step.Reach.Position.X)
			dz := int64(member.Actor.Z) - int64(step.Reach.Position.Z)
			radius := int64(step.Reach.Radius)
			if !absWithin(dx, radius) || !absWithin(dz, radius) || dx*dx+dz*dz > radius*radius {
				return questCursor{}, errQuestObjective
			}
		} else if step.Defeats > 0 {
			if cursor.Count < step.Defeats {
				return questCursor{}, errQuestObjective
			}
		} else if !cursor.Playing {
			return questCursor{}, errQuestObjective
		}
		cursor.Playing = false
		if current+1 == len(quest.Steps) {
			cursor.Completed, cursor.Entered, cursor.EntryAuthorized = true, false, false
		} else {
			cursor.Step = quest.Steps[current+1].Key
			cursor.Count = 0
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_quests SET step_key=$3::varchar, entered=$4, completed=$5, playing=$6, objective_count=$7, entry_authorized=$9,
		step_since=CASE WHEN step_key <> $3::varchar THEN $8::timestamptz ELSE step_since END
		WHERE account_id=$1 AND quest_key=$2`, account, quest.Key, cursor.Step, cursor.Entered, cursor.Completed,
		cursor.Playing, cursor.Count, time.Now().UTC(), cursor.EntryAuthorized)
	return cursor, err
}

func changeQuestParticipation(ctx context.Context, tx *sql.Tx, account string, member RoomObservation,
	quest QuestDefinition, cursor questCursor, enter bool, interaction string) (questCursor, error) {
	if cursor.Completed || enter && cursor.Entered {
		return cursor, nil
	}
	if !enter && quest.Required {
		return questCursor{}, identity.ErrForbidden
	}
	if enter {
		index := quest.stepIndex(cursor.Step)
		if index < 0 {
			return questCursor{}, postgres.ErrConflict
		}
		var err error
		if quest.entryTrigger() == questEnterInteract {
			err = quest.checkInteraction(member, interaction)
		} else {
			err = checkQuestPosition(member, quest, quest.Steps[index])
		}
		if err != nil {
			return questCursor{}, err
		}
	}
	if err := setQuestParticipation(ctx, tx, account, quest.Key, enter); err != nil {
		return questCursor{}, err
	}
	cursor.Entered, cursor.EntryAuthorized, cursor.Playing = enter, enter, cursor.Playing && enter
	return cursor, nil
}

func checkQuestPosition(member RoomObservation, quest QuestDefinition, step QuestStep) error {
	if member.Mode != step.Mode || combat.ReadView(member.Actor).GetHealth() <= 0 ||
		quest.Area != nil && !quest.Area.Bounds.Contains(exploration.Point{X: member.Actor.X, Z: member.Actor.Z}) {
		return errQuestObjective
	}
	return nil
}

func absWithin(value, limit int64) bool { return value >= -limit && value <= limit }
