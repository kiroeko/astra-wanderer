package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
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
	save.PlayerLevel = s.progression.playerLevel(save.PlayerExperience, save.UnlockedWorldLevel)
	cursors, err := readQuestCursors(ctx, s.Store.DB(), account)
	if err != nil {
		return PlayerSave{}, err
	}
	for _, quest := range s.quests {
		cursor := cursors[quest.Key]
		if !cursor.Entered && (!quest.Required || cursor.Completed) {
			continue
		}
		view, err := s.quests.view(quest, cursors)
		if err != nil {
			return PlayerSave{}, err
		}
		if quest.Required && !cursor.Completed {
			if !cursor.Entered {
				return PlayerSave{}, postgres.ErrConflict
			}
			save.RequiredQuest = &view
		} else if view.Status == "entered" {
			save.ActiveQuests = append(save.ActiveQuests, view)
			if quest.Kind == "main" {
				save.MainQuest = &view
			}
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
		save, err := readPlayerSave(r.Context(), s.Store.DB(), user.ID)
		if err != nil {
			return err
		}
		cursors, err := readQuestCursors(r.Context(), s.Store.DB(), user.ID)
		if err != nil {
			return err
		}
		views := make([]QuestView, 0, len(s.quests))
		for _, quest := range s.quests {
			view, err := s.quests.view(quest, cursors)
			if err != nil {
				return err
			}
			if rank := s.progression.breakthroughRank(quest.Key); rank > 0 {
				view.BreakthroughLevel = breakthroughLevels[rank-2]
				if !s.progression.canStartBreakthrough(save.PlayerExperience, save.UnlockedWorldLevel, rank) {
					view.Status = "locked"
				}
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
		if err := lockQuestProgress(ctx, tx, user.ID); err != nil {
			return QuestView{}, err
		}
		if err := s.checkBreakthrough(ctx, tx, user.ID, quest.Key); err != nil {
			return QuestView{}, err
		}
		cursors, err := readQuestCursors(ctx, tx, user.ID)
		if err != nil {
			return QuestView{}, err
		}
		cursor := cursors[quest.Key]
		if main, active := s.quests.mainQuest(cursors); active && main.Key != quest.Key {
			if r.Method == http.MethodPut && cursor.Key != "" {
				return s.quests.view(quest, cursors)
			}
			return QuestView{}, errQuestActivity
		}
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
		var projection questRoomProjection
		apply := func(tx *sql.Tx, observed RoomObservation) error {
			member = observed
			if !member.HasActor {
				return errQuestObjective
			}
			var policy combat.ActivityPolicy
			var err error
			view, policy, err = s.changeRoomQuestTx(ctx, tx, user.ID, r.PathValue("step"), action, member, quest, input.Interaction)
			if err != nil {
				return err
			}
			retire := quest.RoomVariant == member.Mode && view.Status != "entered"
			projection, err = saveQuestRoomProjection(ctx, tx, member, user.ID, policy, retire)
			return err
		}
		var err error
		if quest.Kind == "main" && member.Personal {
			if s.EditableWorld == nil {
				return errQuestActivity
			}
			err = s.EditableWorld.UpdateEditableMemberWorld(ctx, member.ID, user, input.Character,
				func(tx *sql.Tx, _ worlds.Snapshot, observed RoomObservation) (json.RawMessage, error) {
					if observed.Owner != user.ID {
						return nil, errQuestEntry
					}
					return nil, apply(tx, observed)
				})
		} else {
			_, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
				if _, err := seat.LockCharacter(ctx, tx); err != nil {
					return struct{}{}, err
				}
				return struct{}{}, apply(tx, member)
			})
		}
		if err != nil {
			return err
		}
		if projection.generation == 0 {
			return nil
		}
		return s.applyQuestRoomProjection(ctx, projection)
	})
	if err == nil && (quest.PlayerXP > 0 || s.progression.breakthroughRank(quest.Key) != 0) &&
		action == completeQuestStep && view.Status == "completed" {
		s.publishWorldCombatRank(ctx, user.ID)
	}
	return httpjson.OK(w, view, err)
}

func (s *Service) changeRoomQuestTx(ctx context.Context, tx *sql.Tx, account, step string, action questAction,
	member RoomObservation, quest QuestDefinition, interaction string) (QuestView, combat.ActivityPolicy, error) {
	var policy combat.ActivityPolicy
	var writer assets.Writer
	if action == completeQuestStep && (quest.PlayerXP > 0 || s.progression.breakthroughRank(quest.Key) != 0) {
		var err error
		writer, err = lockPlayerBackpack(ctx, tx, account)
		if err != nil {
			return QuestView{}, policy, err
		}
	}
	if err := lockQuestProgress(ctx, tx, account); err != nil {
		return QuestView{}, policy, err
	}
	if err := s.checkBreakthrough(ctx, tx, account, quest.Key); err != nil {
		return QuestView{}, policy, err
	}
	cursors, err := readQuestCursors(ctx, tx, account)
	if err != nil {
		return QuestView{}, policy, err
	}
	active, entered := s.quests.entered(cursors)
	if entered && active.Key != quest.Key && (active.Kind == "main" || quest.Kind != "main" && quest.restrictsActivity()) {
		return QuestView{}, policy, errQuestActivity
	}
	cursor := cursors[quest.Key]
	previousStage := active.guardStage(cursors[active.Key].Step, s.layouts[member.Mode])
	if cursor.Key == "" {
		if action != enterQuest || quest.entryTrigger() == questEnterManual {
			return QuestView{}, policy, postgres.ErrNotFound
		}
		if err := acceptQuest(ctx, tx, account, quest); err != nil {
			return QuestView{}, policy, err
		}
		cursor = questCursor{Key: quest.Key, Step: quest.Steps[0].Key}
	}
	// Delayed combat results can update this objective independently.
	if err := tx.QueryRowContext(ctx, `SELECT objective_count FROM player_quests
		WHERE account_id=$1 AND quest_key=$2 FOR UPDATE`, account, quest.Key).Scan(&cursor.Count); err != nil {
		return QuestView{}, policy, err
	}
	if action == startQuestDialogue {
		for key, other := range cursors {
			if key != quest.Key && other.Playing {
				return QuestView{}, policy, postgres.ErrConflict
			}
		}
	}
	updated, err := s.advanceQuest(ctx, tx, writer, account, step, action, member, quest, cursor, interaction)
	if err != nil {
		return QuestView{}, policy, err
	}
	cursors[quest.Key] = updated
	next, _ := s.quests.entered(cursors)
	stage := next.guardStage(cursors[next.Key].Step, s.layouts[member.Mode])
	changed := active.Key != next.Key && (active.Area != nil || next.Area != nil)
	changed = changed || (stage != nil || previousStage != nil) &&
		(stage == nil || previousStage == nil || !slices.Equal(previousStage.Enabled, stage.Enabled))
	if changed {
		_, err = tx.ExecContext(ctx, `UPDATE player_saves SET quest_revision=quest_revision+1 WHERE account_id=$1`, account)
	}
	if err == nil && (changed || quest.Area != nil || stage != nil) {
		err = tx.QueryRowContext(ctx, `SELECT quest_revision FROM player_saves WHERE account_id=$1`, account).Scan(&policy.Revision)
		policy.GuardStage = stage
		if next.Area != nil && next.Area.Mode == member.Mode {
			policy.Bounds = next.Area.motionBounds()
			policy.LockCharacterSwitch = next.Required
		}
	}
	if err != nil {
		return QuestView{}, combat.ActivityPolicy{}, err
	}
	view, err := s.quests.view(quest, cursors)
	return view, policy, err
}

func (s *Service) advanceQuest(ctx context.Context, tx *sql.Tx, writer assets.Writer, account, step string, action questAction,
	member RoomObservation, quest QuestDefinition, cursor questCursor, interaction string) (questCursor, error) {
	updated, err := applyQuestAction(ctx, tx, account, step, action, member, quest, cursor, interaction)
	if err != nil {
		return questCursor{}, err
	}
	if quest.Kind == "main" && cursor.Entered != updated.Entered {
		if updated.Entered {
			err = s.startMainQuest(ctx, tx, account, quest, member)
		} else {
			err = closeMainQuestRun(ctx, tx, account, quest.Key)
		}
		if err != nil {
			return questCursor{}, err
		}
	}
	if !cursor.Completed && updated.Completed {
		if err := s.finishQuestWorldUnlocks(ctx, tx, account, quest); err != nil {
			return questCursor{}, err
		}
		if err := s.applyPlayerExperience(ctx, tx, writer, account, "quest/"+quest.Key, quest.PlayerXP,
			s.progression.breakthroughRank(quest.Key)); err != nil {
			return questCursor{}, err
		}
		if err := s.objectives.record(ctx, tx, objectiveEvent{Kind: objectiveQuest, Map: member.Mode, Source: quest.Key,
			Key: quest.Key, At: time.Now().UTC(), Account: account}); err != nil {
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
		} else if len(step.WorldObjects) != 0 {
			if !member.Personal || member.WorldID == "" {
				return questCursor{}, errQuestObjective
			}
			saved, err := worlds.ReadPersonal(ctx, tx, member.WorldID)
			if err != nil {
				return questCursor{}, worlds.StateError(err)
			}
			active, err := exploration.ActiveWorldObjects(saved.Data, member.Mode)
			if err != nil {
				return questCursor{}, err
			}
			for _, object := range step.WorldObjects {
				if !slices.Contains(active, object) {
					return questCursor{}, errQuestObjective
				}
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
