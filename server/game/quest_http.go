package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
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
	save.PlayerLevel = s.progression.PlayerLevel(save.PlayerExperience, save.UnlockedWorldLevel)
	cursors, err := quests.ReadCursors(ctx, s.Store.DB(), account)
	if err != nil {
		return PlayerSave{}, err
	}
	for _, quest := range s.quests {
		cursor := cursors[quest.Key]
		if !cursor.Entered && (!quest.Required || cursor.Completed) {
			continue
		}
		view, err := s.quests.View(quest, cursors)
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
		cursors, err := quests.ReadCursors(r.Context(), s.Store.DB(), user.ID)
		if err != nil {
			return err
		}
		views := make([]quests.View, 0, len(s.quests))
		level := s.progression.PlayerLevel(save.PlayerExperience, save.UnlockedWorldLevel)
		for _, quest := range s.quests {
			view, err := s.quests.View(quest, cursors)
			if err != nil {
				return err
			}
			requiredLevel, ready := s.progression.QuestBreakthrough(quest.Key, save.PlayerExperience, save.UnlockedWorldLevel)
			view.BreakthroughLevel = requiredLevel
			if !ready {
				view.Status = "locked"
			}
			if quest.Requirements != nil && view.Status != "completed" {
				met, err := quest.Requirements.Met(r.Context(), s.Store.DB(), user.ID, level)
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
		quest, found := s.quests.Find(r.PathValue("quest"))
		if !found {
			return postgres.ErrNotFound
		}
		if quest.AcceptsInLiveWorld() {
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
	quest quests.Definition, routes GameplayRoutes) error {
	ctx := r.Context()
	if _, err := quests.ReadCursor(ctx, s.Store.DB(), user.ID, quest.Key); err == nil {
		return s.changeQuestAcceptance(w, r, user)
	} else if !postgres.IsMissing(err) {
		return err
	}
	if s.ActivityRooms == nil || s.Exploration == nil {
		return quests.ErrEntry
	}
	var character string
	if err := s.Store.DB().QueryRowContext(ctx, "SELECT protagonist_id FROM player_saves WHERE account_id=$1", user.ID).Scan(&character); err != nil {
		return err
	}
	room, err := s.ActivityRooms.CharacterRoom(ctx, character)
	if dungeonRoomMissing(err) || err == nil && room.ID == "" {
		return quests.ErrEntry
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
	return httpjson.OK(w, view, backpack.HTTPError(err))
}

func (s *Service) changeQuestAcceptance(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	quest, found := s.quests.Find(r.PathValue("quest"))
	if !found {
		return postgres.ErrNotFound
	}
	ctx := r.Context()
	view, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (quests.View, error) {
		if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
			return quests.View{}, err
		}
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return quests.View{}, err
		}
		if err := quests.LockProgressTx(ctx, tx, user.ID); err != nil {
			return quests.View{}, err
		}
		if err := s.progression.CheckQuestEntryTx(ctx, tx, user.ID, quest.Key); err != nil {
			return quests.View{}, err
		}
		cursors, err := quests.ReadCursors(ctx, tx, user.ID)
		if err != nil {
			return quests.View{}, err
		}
		cursor := cursors[quest.Key]
		if main, active := s.quests.MainQuest(cursors); active && main.Key != quest.Key {
			if r.Method == http.MethodPut && cursor.Key != "" {
				return s.quests.View(quest, cursors)
			}
			return quests.View{}, errQuestActivity
		}
		if r.Method == http.MethodDelete {
			if !quest.Abandonable || cursor.Completed {
				return quests.View{}, identity.ErrForbidden
			}
			if cursor.Entered {
				return quests.View{}, postgres.ErrConflict
			}
			if err := retireQuestWorld(ctx, tx, user.ID, cursor); err != nil {
				return quests.View{}, err
			}
			err := quests.AbandonTx(ctx, tx, user.ID, quest.Key)
			return quests.View{Definition: quest, Status: "available"}, err
		}
		if cursor.Key == "" {
			if err := s.requireQuestUnlock(ctx, tx, user.ID, quest); err != nil {
				return quests.View{}, err
			}
			if quest.EntryTrigger() == quests.EnterOnAccept {
				if quest.RoomVariant == "" && quest.RestrictsActivity() {
					return quests.View{}, quests.ErrEntry
				}
				if active, entered := s.quests.Entered(cursors); entered && (active.Required || questUsesActivitySlot(quest)) {
					return quests.View{}, errQuestActivity
				}
				if questUsesActivitySlot(quest) {
					if err := s.requireDungeonSlotAvailableTx(ctx, tx, user.ID, "", ""); err != nil {
						return quests.View{}, err
					}
				}
			}
			if err := quests.AcceptTx(ctx, tx, user.ID, quest); err != nil {
				return quests.View{}, err
			}
			if quest.EntryTrigger() == quests.EnterOnAccept {
				if err := quests.ParticipateTx(ctx, tx, user.ID, quest.Key, true); err != nil {
					return quests.View{}, err
				}
			}
			cursor, err = quests.ReadCursor(ctx, tx, user.ID, quest.Key)
			if err != nil {
				return quests.View{}, err
			}
		}
		return quest.View(cursor)
	})
	return httpjson.OK(w, view, err)
}

func (s *Service) changeRoomQuest(w http.ResponseWriter, r *http.Request, user identity.Identity, action questAction) error {
	quest, found := s.quests.Find(r.PathValue("quest"))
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
	return httpjson.OK(w, view, backpack.HTTPError(err))
}

type roomQuestInput struct {
	Character      string `json:"character_id"`
	Interaction    string `json:"interaction_key,omitempty"`
	Attempt        int64  `json:"attempt,omitempty"`
	ConfirmRestart bool   `json:"confirm_restart,omitempty"`
}

func (s *Service) runRoomQuest(ctx context.Context, user identity.Identity, room, step string,
	quest quests.Definition, action questAction, input roomQuestInput) (quests.View, error) {
	var view quests.View
	err := s.Exploration.WithMember(room, user, input.Character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		var projection quests.RoomProjection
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
		breakthrough := action == enterQuest && s.progression.BreakthroughRank(quest.Key) != 0
		if member.Personal && (quest.Kind == "main" || breakthrough) {
			if s.EditableWorld == nil {
				return errQuestActivity
			}
			err = s.EditableWorld.UpdateEditableMemberWorld(ctx, member.ID, user, input.Character,
				func(tx *sql.Tx, _ worlds.Snapshot, observed RoomObservation) (json.RawMessage, error) {
					if observed.Owner != user.ID {
						return nil, quests.ErrEntry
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
		if projection.Generation == 0 {
			return nil
		}
		return s.applyQuestRoomProjection(ctx, projection)
	})
	if err == nil && (quest.PlayerXP > 0 || s.progression.BreakthroughRank(quest.Key) != 0) &&
		action == completeQuestStep && view.Status == "completed" {
		s.publishWorldCombatRank(ctx, user.ID)
	}
	return view, err
}

func (s *Service) changeRoomQuestTx(ctx context.Context, tx *sql.Tx, account, step string, action questAction,
	member RoomObservation, quest quests.Definition, interaction string, expectedAttempt int64) (quests.View, combat.ActivityPolicy, error) {
	var policy combat.ActivityPolicy
	var writer assets.Writer
	if action == completeQuestStep && s.questUsesBackpack(quest) {
		var err error
		writer, err = backpack.LockTx(ctx, tx, account)
		if err != nil {
			return quests.View{}, policy, err
		}
	}
	if err := quests.LockProgressTx(ctx, tx, account); err != nil {
		return quests.View{}, policy, err
	}
	if err := s.progression.CheckQuestEntryTx(ctx, tx, account, quest.Key); err != nil {
		return quests.View{}, policy, err
	}
	cursors, err := quests.ReadCursors(ctx, tx, account)
	if err != nil {
		return quests.View{}, policy, err
	}
	active, entered := s.quests.Entered(cursors)
	if entered && active.Key != quest.Key && (active.Kind == "main" || questUsesActivitySlot(quest)) {
		return quests.View{}, policy, errQuestActivity
	}
	cursor := cursors[quest.Key]
	if cursor.Attempt != expectedAttempt {
		return quests.View{}, policy, errQuestAttempt
	}
	if action == enterQuest && !cursor.Entered && !cursor.Completed {
		if questUsesActivitySlot(quest) {
			if err := s.requireDungeonSlotAvailableTx(ctx, tx, account, "", ""); err != nil {
				return quests.View{}, policy, err
			}
		}
		if quest.AcceptsInLiveWorld() {
			world, err := scene.ReadMainWorld(ctx, tx, member.Owner, member.WorldID)
			switch {
			case postgres.IsMissing(err) || err == nil && (!member.Personal || !s.landings().InMainWorld(world.Mode, member.Mode)):
				return quests.View{}, policy, quests.ErrEntry
			case err != nil:
				return quests.View{}, policy, err
			}
		}
		if err := s.requireQuestUnlock(ctx, tx, account, quest); err != nil {
			return quests.View{}, policy, err
		}
		if s.progression.BreakthroughRank(quest.Key) != 0 {
			if err := s.checkBreakthroughWorld(ctx, tx, account, member); err != nil {
				return quests.View{}, policy, err
			}
		}
	}
	if member.Mode == quest.RoomVariant && !cursor.Completed && (cursor.Key == "" || member.Personal && cursor.WorldID != member.WorldID) {
		return quests.View{}, policy, errQuestActivity
	}
	if quest.Kind == "main" && cursor.Entered && member.Mode != quest.RoomVariant {
		world, err := quests.ReadMainWorld(ctx, tx, account, quest.Key)
		if err != nil {
			return quests.View{}, policy, err
		}
		if !member.Personal || member.WorldID != world {
			return quests.View{}, policy, errQuestActivity
		}
	}
	previousStage := active.GuardStage(cursors[active.Key].Step, s.layouts[member.Mode])
	if cursor.Key == "" {
		if action != enterQuest || quest.EntryTrigger() == quests.EnterManual {
			return quests.View{}, policy, postgres.ErrNotFound
		}
		if err := quests.AcceptTx(ctx, tx, account, quest); err != nil {
			return quests.View{}, policy, err
		}
		cursor, err = quests.ReadCursor(ctx, tx, account, quest.Key)
		if err != nil {
			return quests.View{}, policy, err
		}
	}
	cursor.Count, err = quests.LockObjectiveCountTx(ctx, tx, account, quest.Key)
	if err != nil {
		return quests.View{}, policy, err
	}
	if action == startQuestDialogue {
		for key, other := range cursors {
			otherQuest, defined := s.quests.Find(key)
			if defined && key != quest.Key && other.Playing && otherQuest.Kind == quest.Kind {
				return quests.View{}, policy, postgres.ErrConflict
			}
		}
	}
	updated, err := s.advanceQuest(ctx, tx, writer, account, step, action, member, quest, cursor, interaction, time.Time{})
	if err != nil {
		return quests.View{}, policy, err
	}
	cursors[quest.Key] = updated
	next, _ := s.quests.Entered(cursors)
	stage := next.GuardStage(cursors[next.Key].Step, s.layouts[member.Mode])
	changed := active.Key != next.Key && (active.Area != nil || next.Area != nil)
	changed = changed || (stage != nil || previousStage != nil) &&
		(stage == nil || previousStage == nil || !slices.Equal(previousStage.Enabled, stage.Enabled))
	changed = changed || !cursor.Completed && updated.Completed && quest.CompletionReturn != nil
	if changed {
		err = quests.AdvanceRevisionTx(ctx, tx, account)
	}
	if err == nil && (changed || quest.Area != nil || stage != nil) {
		policy.Revision, err = quests.ReadRevision(ctx, tx, account)
		policy.GuardStage = stage
		if next.Area != nil && next.Area.Mode == member.Mode {
			policy.Bounds = next.Area.MotionBounds()
			policy.LockCharacterSwitch = next.Required
		}
	}
	if err != nil {
		return quests.View{}, combat.ActivityPolicy{}, err
	}
	view, err := s.quests.View(quest, cursors)
	return view, policy, err
}

func (s *Service) advanceQuest(ctx context.Context, tx *sql.Tx, writer assets.Writer, account, step string, action questAction,
	member RoomObservation, quest quests.Definition, cursor quests.Cursor, interaction string, occurredAt time.Time) (quests.Cursor, error) {
	updated, err := s.applyQuestAction(ctx, tx, writer, account, step, action, member, quest, cursor, interaction)
	if err != nil {
		return quests.Cursor{}, err
	}
	if quest.Kind == "main" && cursor.Entered != updated.Entered {
		if updated.Entered {
			err = s.startMainQuest(ctx, tx, account, quest, member)
		} else {
			err = quests.CloseMainRunTx(ctx, tx, account, quest.Key)
		}
		if err != nil {
			return quests.Cursor{}, err
		}
	}
	if !cursor.Completed && updated.Completed {
		if occurredAt.IsZero() {
			occurredAt = time.Now().UTC()
		}
		if err := s.finishQuestWorldUnlocks(ctx, tx, account, quest); err != nil {
			return quests.Cursor{}, err
		}
		experience, err := s.applyPlayerExperience(ctx, tx, account, quest.PlayerXP, s.progression.BreakthroughRank(quest.Key))
		if err != nil {
			return quests.Cursor{}, err
		}
		if err := s.objectives.RecordTx(ctx, tx, objectives.Event{Kind: objectives.QuestCompleted, Map: member.Mode, Source: quest.Key,
			Key: quest.Key, At: occurredAt, Account: account}); err != nil {
			return quests.Cursor{}, err
		}
		updated.RewardReceipt, err = s.grantQuestReward(ctx, tx, writer, account, quest, cursor.Attempt, experience)
		if err != nil {
			return quests.Cursor{}, err
		}
	}
	if action == exitQuest || updated.Completed {
		if cursor.Entered {
			if err := s.stageQuestLanding(ctx, tx, account, quest, cursor, member, updated.Completed); err != nil {
				return quests.Cursor{}, err
			}
		}
		if err := retireQuestWorld(ctx, tx, account, cursor); err != nil {
			return quests.Cursor{}, err
		}
		updated.WorldID = ""
		if cursor.Origin != nil {
			if err := quests.SetOriginTx(ctx, tx, account, quest.Key, nil); err != nil {
				return quests.Cursor{}, err
			}
			updated.Origin = nil
		}
	}
	return updated, nil
}

func (s *Service) questUsesBackpack(quest quests.Definition) bool {
	return quest.Reward != nil || quest.PlayerXP > 0 || s.progression.BreakthroughRank(quest.Key) != 0 ||
		slices.ContainsFunc(quest.Steps, func(step quests.Step) bool { return len(step.RequiredItems) != 0 })
}

func (s *Service) applyQuestAction(ctx context.Context, tx *sql.Tx, writer assets.Writer, account, requestedStep string, action questAction,
	member RoomObservation, quest quests.Definition, cursor quests.Cursor, interaction string) (quests.Cursor, error) {
	if action == enterQuest || action == exitQuest {
		return s.changeQuestParticipation(ctx, tx, account, member, quest, cursor, action == enterQuest, interaction)
	}
	index, current := quest.StepIndex(requestedStep), quest.StepIndex(cursor.Step)
	if index < 0 || current < 0 {
		return quests.Cursor{}, postgres.ErrNotFound
	}
	if cursor.Completed || index < current {
		return cursor, nil
	}
	if !cursor.Entered || index != current {
		return quests.Cursor{}, postgres.ErrConflict
	}
	step := quest.Steps[current]
	if action == completeQuestDungeon {
		if !step.DungeonClear || cursor.WorldID == "" || cursor.WorldID != member.WorldID || member.Mode != step.Mode {
			return quests.Cursor{}, errQuestObjective
		}
	} else {
		if step.DungeonClear {
			return quests.Cursor{}, errQuestObjective
		}
		if err := checkQuestPosition(member, quest, step); err != nil {
			return quests.Cursor{}, err
		}
	}
	if action == startQuestDialogue {
		if step.Dialogue == "" {
			return quests.Cursor{}, httpjson.ErrInvalid
		}
		cursor.Playing = true
	} else {
		if step.Reach != nil {
			if !s.layouts[step.Mode].CanInteractAt(member.Actor, step.Reach.Position, step.Reach.Radius) {
				return quests.Cursor{}, errQuestObjective
			}
		} else if at := step.Interaction; at != nil {
			if interaction != at.Key {
				return quests.Cursor{}, errQuestObjective
			}
			if err := s.questInteractionAt(ctx, tx, member, at.Position, at.Radius, errQuestObjective); err != nil {
				return quests.Cursor{}, err
			}
		} else if step.Defeats > 0 {
			if cursor.Count < step.Defeats {
				return quests.Cursor{}, errQuestObjective
			}
		} else if len(step.WorldObjects) != 0 {
			if !member.Personal || member.WorldID == "" {
				return quests.Cursor{}, errQuestObjective
			}
			active, err := exploration.ReadOpenMechanisms(ctx, tx, member.WorldID, member.Mode)
			if err != nil {
				return quests.Cursor{}, err
			}
			for _, object := range step.WorldObjects {
				if !active[object] {
					return quests.Cursor{}, errQuestObjective
				}
			}
		} else if step.Dialogue != "" && !cursor.Playing {
			return quests.Cursor{}, errQuestObjective
		}
		if err := quests.ApplyStepItems(ctx, tx, writer, s.inventory, account, quest, cursor.Attempt, step); err != nil {
			return quests.Cursor{}, err
		}
		cursor.Playing = false
		if current+1 == len(quest.Steps) {
			cursor.Completed, cursor.Entered, cursor.EntryAuthorized = true, false, false
		} else {
			cursor.Step = quest.Steps[current+1].Key
			cursor.Count = 0
		}
	}
	err := quests.WriteProgressTx(ctx, tx, account, quest.Key, cursor)
	return cursor, err
}

func (s *Service) changeQuestParticipation(ctx context.Context, tx *sql.Tx, account string, member RoomObservation,
	quest quests.Definition, cursor quests.Cursor, enter bool, interaction string) (quests.Cursor, error) {
	if cursor.Completed || enter && cursor.Entered {
		return cursor, nil
	}
	if !enter && quest.Required {
		return quests.Cursor{}, identity.ErrForbidden
	}
	if !enter && quest.Kind == "main" && cursor.Entered {
		return quests.RestartTx(ctx, tx, account, quest.Key, quest.Steps[0].Key)
	}
	if enter {
		index := quest.StepIndex(cursor.Step)
		if index < 0 {
			return quests.Cursor{}, postgres.ErrConflict
		}
		var err error
		if quest.EntryTrigger() == quests.EnterInteract {
			at := quest.Entry.Location
			if member.Mode != at.Mode || interaction != at.Interaction || combat.ReadView(member.Actor).GetHealth() <= 0 ||
				quest.Area != nil && quest.Area.Mode == member.Mode && !quest.Area.Bounds.ContainsPosition(member.Actor.X, member.Actor.Y, member.Actor.Z) {
				return quests.Cursor{}, quests.ErrEntry
			}
			err = s.questInteractionAt(ctx, tx, member, spatial.Point(at.Position), at.Radius, quests.ErrEntry)
		} else if quest.Dungeon != nil && quest.Steps[index].DungeonClear && member.Mode != quest.RoomVariant {
			if !member.HasActor || combat.ReadView(member.Actor).GetHealth() <= 0 {
				return quests.Cursor{}, quests.ErrEntry
			}
		} else {
			err = checkQuestPosition(member, quest, quest.Steps[index])
		}
		if err != nil {
			return quests.Cursor{}, err
		}
	}
	if err := quests.ParticipateTx(ctx, tx, account, quest.Key, enter); err != nil {
		return quests.Cursor{}, err
	}
	cursor.Entered, cursor.EntryAuthorized, cursor.Playing = enter, enter, cursor.Playing && enter
	return cursor, nil
}

func checkQuestPosition(member RoomObservation, quest quests.Definition, step quests.Step) error {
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
