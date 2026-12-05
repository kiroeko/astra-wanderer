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
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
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

var errQuestAttempt = &httpapi.HTTPError{Status: http.StatusConflict, Code: "quest_attempt_changed",
	Message: "the quest attempt has changed"}

var errQuestExitConfirmation = &httpapi.HTTPError{Status: http.StatusConflict, Code: "quest_exit_confirmation_required",
	Message: "confirm that you want to restart the current main quest"}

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
		if cursor.Playing && view.Status == "entered" && view.Current != nil {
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
		level := s.progression.playerLevel(save.PlayerExperience, save.UnlockedWorldLevel)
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
			if quest.Requirements != nil && view.Status != "completed" {
				met, err := quest.Requirements.met(r.Context(), s.Store.DB(), user.ID, level)
				if err != nil {
					return err
				}
				if !met {
					view.Status = "locked"
				}
			}
			if view.Status != "completed" && view.Status != "locked" {
				met, err := s.questAffinityMet(r.Context(), s.Store.DB(), user.ID, quest.Key)
				if err != nil {
					return err
				}
				if !met {
					view.Status = "locked"
				}
			}
			views = append(views, view)
		}
		return httpjson.OK(w, views, nil)
	})
	routes.Protect("PUT /v1/quests/{quest}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		quest, found := s.quests.find(r.PathValue("quest"))
		if !found {
			return postgres.ErrNotFound
		}
		if quest.acceptsInLiveWorld() {
			return s.acceptInLiveWorld(w, r, user, quest, routes)
		}
		return s.changeQuestAcceptance(w, r, user)
	})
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
	completeQuestDungeon
)

func (s *Service) roomQuestAction(action questAction) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		return s.changeRoomQuest(w, r, user, action)
	}
}

func (s *Service) acceptInLiveWorld(w http.ResponseWriter, r *http.Request, user identity.Identity,
	quest QuestDefinition, routes GameplayRoutes) error {
	ctx := r.Context()
	if _, err := readQuestCursor(ctx, s.Store.DB(), user.ID, quest.Key); err == nil {
		return s.changeQuestAcceptance(w, r, user)
	} else if !postgres.IsMissing(err) {
		return err
	}
	if s.ActivityRooms == nil || s.Exploration == nil {
		return errQuestEntry
	}
	var character string
	if err := s.Store.DB().QueryRowContext(ctx, "SELECT protagonist_id FROM player_saves WHERE account_id=$1", user.ID).Scan(&character); err != nil {
		return err
	}
	room, err := s.ActivityRooms.CharacterRoom(ctx, character)
	if dungeonRoomMissing(err) || err == nil && room.ID == "" {
		return errQuestEntry
	}
	if err != nil {
		return err
	}
	if forwarded, err := routes.RouteRoom(w, r, room.ID); forwarded || err != nil {
		return err
	}
	view, err := s.runRoomQuest(ctx, user, room.ID, "", quest, enterQuest, roomQuestInput{Character: character})
	if err == errQuestAttempt {
		// Concurrent accepts can commit before this request acquires the quest lock.
		return s.changeQuestAcceptance(w, r, user)
	}
	return httpjson.OK(w, view, inventoryError(err))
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
			if err := s.requireQuestUnlock(ctx, tx, user.ID, quest); err != nil {
				return QuestView{}, err
			}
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
			if quest.entryTrigger() == questEnterOnAccept {
				if err := setQuestParticipation(ctx, tx, user.ID, quest.Key, true); err != nil {
					return QuestView{}, err
				}
			}
			cursor, err = readQuestCursor(ctx, tx, user.ID, quest.Key)
			if err != nil {
				return QuestView{}, err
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
	var input roomQuestInput
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) || input.Attempt < 0 ||
		(action != enterQuest && input.Attempt <= 0) ||
		input.Interaction != "" && (action != enterQuest && action != completeQuestStep || !keys.Valid(input.Interaction, 64)) {
		return httpjson.ErrInvalid
	}
	if action == exitQuest && quest.Kind == "main" && !quest.Required && !input.ConfirmRestart {
		return errQuestExitConfirmation
	}
	view, err := s.runRoomQuest(r.Context(), user, r.PathValue("room"), r.PathValue("step"), quest, action, input)
	return httpjson.OK(w, view, inventoryError(err))
}

type roomQuestInput struct {
	Character      string `json:"character_id"`
	Interaction    string `json:"interaction_key,omitempty"`
	Attempt        int64  `json:"attempt,omitempty"`
	ConfirmRestart bool   `json:"confirm_restart,omitempty"`
}

func (s *Service) runRoomQuest(ctx context.Context, user identity.Identity, room, step string,
	quest QuestDefinition, action questAction, input roomQuestInput) (QuestView, error) {
	var view QuestView
	err := s.Exploration.WithMember(room, user, input.Character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		var projection questRoomProjection
		apply := func(tx *sql.Tx, observed RoomObservation) error {
			member = observed
			if !member.HasActor {
				return errQuestObjective
			}
			var policy combat.ActivityPolicy
			var err error
			view, policy, err = s.changeRoomQuestTx(ctx, tx, user.ID, step, action, member, quest, input.Interaction, input.Attempt)
			if err != nil {
				return err
			}
			retire := quest.RoomVariant == member.Mode && view.Status != "entered"
			var landing *netcode.SpatialPosition
			if policy.Revision != 0 && view.Status == "completed" && quest.CompletionReturn != nil && !retire {
				if quest.CompletionReturn.Mode == member.Mode {
					landing = &quest.CompletionReturn.Position
				} else {
					retire = true
				}
			}
			projection, err = saveQuestRoomProjection(ctx, tx, member, user.ID, policy, retire, landing)
			return err
		}
		var err error
		breakthrough := action == enterQuest && s.progression.breakthroughRank(quest.Key) != 0
		if member.Personal && (quest.Kind == "main" || breakthrough) {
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
	return view, err
}

func (s *Service) changeRoomQuestTx(ctx context.Context, tx *sql.Tx, account, step string, action questAction,
	member RoomObservation, quest QuestDefinition, interaction string, expectedAttempt int64) (QuestView, combat.ActivityPolicy, error) {
	var policy combat.ActivityPolicy
	var writer assets.Writer
	if action == completeQuestStep && s.questUsesBackpack(quest) {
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
	if cursor.Attempt != expectedAttempt {
		return QuestView{}, policy, errQuestAttempt
	}
	if action == enterQuest && !cursor.Entered && !cursor.Completed {
		if quest.acceptsInLiveWorld() {
			world, err := readMainWorld(ctx, tx, member.Owner, member.WorldID)
			switch {
			case postgres.IsMissing(err) || err == nil && (!member.Personal || !s.inMainWorldMap(world.Mode, member.Mode)):
				return QuestView{}, policy, errQuestEntry
			case err != nil:
				return QuestView{}, policy, err
			}
		}
		if err := s.requireQuestUnlock(ctx, tx, account, quest); err != nil {
			return QuestView{}, policy, err
		}
		if s.progression.breakthroughRank(quest.Key) != 0 {
			if err := s.checkBreakthroughWorld(ctx, tx, account, member); err != nil {
				return QuestView{}, policy, err
			}
		}
	}
	if member.Mode == quest.RoomVariant && !cursor.Completed && (cursor.Key == "" || member.Personal && cursor.WorldID != member.WorldID) {
		return QuestView{}, policy, errQuestActivity
	}
	if quest.Kind == "main" && cursor.Entered && member.Mode != quest.RoomVariant {
		world, err := readMainQuestWorld(ctx, tx, account, quest.Key)
		if err != nil {
			return QuestView{}, policy, err
		}
		if !member.Personal || member.WorldID != world {
			return QuestView{}, policy, errQuestActivity
		}
	}
	previousStage := active.guardStage(cursors[active.Key].Step, s.layouts[member.Mode])
	if cursor.Key == "" {
		if action != enterQuest || quest.entryTrigger() == questEnterManual {
			return QuestView{}, policy, postgres.ErrNotFound
		}
		if err := acceptQuest(ctx, tx, account, quest); err != nil {
			return QuestView{}, policy, err
		}
		cursor, err = readQuestCursor(ctx, tx, account, quest.Key)
		if err != nil {
			return QuestView{}, policy, err
		}
	}
	// Delayed combat results can update this objective independently.
	if err := tx.QueryRowContext(ctx, `SELECT objective_count FROM player_quests
		WHERE account_id=$1 AND quest_key=$2 FOR UPDATE`, account, quest.Key).Scan(&cursor.Count); err != nil {
		return QuestView{}, policy, err
	}
	if action == startQuestDialogue {
		for key, other := range cursors {
			otherQuest, defined := s.quests.find(key)
			if defined && key != quest.Key && other.Playing && otherQuest.Kind == quest.Kind {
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
	changed = changed || !cursor.Completed && updated.Completed && quest.CompletionReturn != nil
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
	updated, err := s.applyQuestAction(ctx, tx, writer, account, step, action, member, quest, cursor, interaction)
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
		updated.RewardReceipt, err = s.grantQuestReward(ctx, tx, writer, account, quest, cursor.Attempt)
		if err != nil {
			return questCursor{}, err
		}
	}
	if action == exitQuest || updated.Completed {
		if cursor.Entered {
			if err := s.stageQuestLanding(ctx, tx, account, quest, cursor, member, updated.Completed); err != nil {
				return questCursor{}, err
			}
		}
		if err := retireQuestWorld(ctx, tx, account, cursor); err != nil {
			return questCursor{}, err
		}
		updated.WorldID = ""
		if cursor.Origin != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE player_quests SET origin=NULL WHERE account_id=$1 AND quest_key=$2`, account, quest.Key); err != nil {
				return questCursor{}, err
			}
			updated.Origin = nil
		}
	}
	return updated, nil
}

func (s *Service) questUsesBackpack(quest QuestDefinition) bool {
	return quest.Reward != nil || quest.PlayerXP > 0 || s.progression.breakthroughRank(quest.Key) != 0 ||
		slices.ContainsFunc(quest.Steps, func(step QuestStep) bool { return len(step.RequiredItems) != 0 })
}

func (s *Service) applyQuestAction(ctx context.Context, tx *sql.Tx, writer assets.Writer, account, requestedStep string, action questAction,
	member RoomObservation, quest QuestDefinition, cursor questCursor, interaction string) (questCursor, error) {
	if action == enterQuest || action == exitQuest {
		return s.changeQuestParticipation(ctx, tx, account, member, quest, cursor, action == enterQuest, interaction)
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
	if action == completeQuestDungeon {
		if !step.DungeonClear || cursor.WorldID == "" || cursor.WorldID != member.WorldID || member.Mode != step.Mode {
			return questCursor{}, errQuestObjective
		}
	} else {
		if step.DungeonClear {
			return questCursor{}, errQuestObjective
		}
		if err := checkQuestPosition(member, quest, step); err != nil {
			return questCursor{}, err
		}
	}
	if action == startQuestDialogue {
		if step.Dialogue == "" {
			return questCursor{}, httpjson.ErrInvalid
		}
		cursor.Playing = true
	} else {
		if step.Reach != nil {
			if !s.layouts[step.Mode].CanInteractAt(member.Actor, step.Reach.Position, step.Reach.Radius) {
				return questCursor{}, errQuestObjective
			}
		} else if at := step.Interaction; at != nil {
			if interaction != at.Key {
				return questCursor{}, errQuestObjective
			}
			if err := s.questInteractionAt(ctx, tx, member, at.Position, at.Radius, errQuestObjective); err != nil {
				return questCursor{}, err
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
		} else if step.Dialogue != "" && !cursor.Playing {
			return questCursor{}, errQuestObjective
		}
		if err := applyQuestStepItems(ctx, writer, quest.Key, cursor.Attempt, step); err != nil {
			return questCursor{}, err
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

func (s *Service) changeQuestParticipation(ctx context.Context, tx *sql.Tx, account string, member RoomObservation,
	quest QuestDefinition, cursor questCursor, enter bool, interaction string) (questCursor, error) {
	if cursor.Completed || enter && cursor.Entered {
		return cursor, nil
	}
	if !enter && quest.Required {
		return questCursor{}, identity.ErrForbidden
	}
	if !enter && quest.Kind == "main" && cursor.Entered {
		if _, err := tx.ExecContext(ctx, `DELETE FROM player_quest_defeats WHERE account_id=$1 AND quest_key=$2`, account, quest.Key); err != nil {
			return questCursor{}, err
		}
		return scanQuestCursor(tx.QueryRowContext(ctx, `UPDATE player_quests SET attempt=DEFAULT,step_key=$3,entered=FALSE,
			entry_authorized=FALSE,playing=FALSE,objective_count=0,retry_room_id=NULL,step_since=clock_timestamp() WHERE account_id=$1 AND quest_key=$2
			RETURNING `+questCursorColumns, account, quest.Key, quest.Steps[0].Key))
	}
	if enter {
		index := quest.stepIndex(cursor.Step)
		if index < 0 {
			return questCursor{}, postgres.ErrConflict
		}
		var err error
		if quest.entryTrigger() == questEnterInteract {
			at := quest.Entry.Location
			if member.Mode != at.Mode || interaction != at.Interaction || combat.ReadView(member.Actor).GetHealth() <= 0 ||
				quest.Area != nil && quest.Area.Mode == member.Mode && !quest.Area.Bounds.ContainsPosition(member.Actor.X, member.Actor.Y, member.Actor.Z) {
				return questCursor{}, errQuestEntry
			}
			err = s.questInteractionAt(ctx, tx, member, spatial.Point(at.Position), at.Radius, errQuestEntry)
		} else if quest.Dungeon != nil && quest.Steps[index].DungeonClear && member.Mode != quest.RoomVariant {
			if !member.HasActor || combat.ReadView(member.Actor).GetHealth() <= 0 {
				return questCursor{}, errQuestEntry
			}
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
		quest.Area != nil && quest.Area.Mode == member.Mode && !quest.Area.Bounds.ContainsPosition(member.Actor.X, member.Actor.Y, member.Actor.Z) {
		return errQuestObjective
	}
	return nil
}

func (s *Service) questInteractionAt(ctx context.Context, tx *sql.Tx, member RoomObservation, position spatial.Point, radius int32, reject error) error {
	layout := s.layouts[member.Mode]
	if layout == nil || !member.HasActor || !layout.CanInteractAt(member.Actor, position, radius) {
		return reject
	}
	reachable, err := interactionReachability(ctx, tx, layout, member)
	if err != nil {
		return err
	}
	if !reachable(member.Actor, position) {
		return reject
	}
	return nil
}
