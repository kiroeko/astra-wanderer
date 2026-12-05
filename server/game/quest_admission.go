package game

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (s *Service) RetireEmptyRoom(room directory.CreateRoom) bool {
	if room.Personal || s.worldPolicies[room.Mode].EndsWhenVacant() {
		return true
	}
	for _, quest := range s.quests {
		if quest.RoomVariant == room.Mode {
			return true
		}
	}
	return false
}

// PreparePlayerAdmission evaluates quests against the room that would actually
// host the character. Normal room modes declare their own simulation data.
func (s *Service) PreparePlayerAdmission(ctx context.Context, room directory.RoomView, profile characters.Profile, raw []byte) ([]byte, error) {
	root := room.Mode
	if layout := s.layouts[root]; layout != nil && layout.Parent != "" {
		root = layout.Parent
	}
	if root != s.startingWorld && s.worldPolicies[root].Lifetime == WorldPermanent && !room.Personal {
		return nil, errQuestActivity
	}
	cursors, err := quests.ReadCursors(ctx, s.Store.DB(), profile.AccountID)
	if err != nil {
		return nil, err
	}
	for _, quest := range s.quests {
		cursor := cursors[quest.Key]
		if quest.RoomVariant == room.Mode {
			if err := s.checkQuestRoomAdmission(ctx, room.ID, profile.AccountID); err != nil {
				return nil, err
			}
			records := s.worldPolicies[room.Mode].RecordChanges
			if cursor.Key == "" || cursor.Completed || !quest.IsVariantStep(cursor) || room.Personal != records || !room.Unlisted || room.Owner != profile.AccountID ||
				quest.EntryTrigger() == quests.EnterInteract && !cursor.EntryAuthorized || quest.Kind == "main" && !cursor.Entered ||
				records && (cursor.WorldID == "" || cursor.WorldID != room.WorldID) {
				return nil, errQuestActivity
			}
			if !cursor.Entered || cursor.Origin == nil {
				cursors, err = s.prepareQuestVariant(ctx, profile.AccountID, quest.Key, cursor.Attempt, true)
				if err != nil {
					return nil, err
				}
				if records && cursors[quest.Key].WorldID != room.WorldID {
					return nil, errQuestActivity
				}
			}
		}
		if quest.Required && !cursor.Completed && !cursor.Entered {
			return nil, errQuestActivity
		}
	}
	quest, entered := s.quests.Entered(cursors)
	raw, err = s.restorePlayerActor(ctx, room, profile, raw)
	if err != nil {
		return nil, err
	}
	if !entered {
		return raw, nil
	}
	cursor := cursors[quest.Key]
	index := quest.StepIndex(cursor.Step)
	if index < 0 {
		return nil, postgres.ErrConflict
	}
	if quest.Kind == "main" {
		world, err := quests.ReadMainWorld(ctx, s.Store.DB(), profile.AccountID, quest.Key)
		if err != nil {
			return nil, err
		}
		inVariant := quest.RoomVariant != "" && room.Mode == quest.RoomVariant && room.Owner == profile.AccountID
		if !inVariant && (!room.Personal || room.WorldID != world) {
			return nil, errQuestActivity
		}
	}
	if (quest.LockTravel || quest.Area != nil || quest.RoomVariant != "") && room.Mode != quest.Steps[index].Mode {
		return nil, errQuestActivity
	}
	var save PlayerSave
	if quest.Required {
		save, err = readPlayerSave(ctx, s.Store.DB(), profile.AccountID)
		if err != nil {
			return nil, err
		}
		if !room.Personal || room.WorldID != save.WorldID || room.Mode != save.WorldMode || profile.ID != save.ProtagonistID {
			return nil, errQuestActivity
		}
	}
	stage := quest.GuardStage(cursor.Step, s.layouts[room.Mode])
	bounded := quest.Area != nil && quest.Area.Mode == room.Mode
	if !bounded && stage == nil {
		return raw, nil
	}
	var restore combat.PlayerProfile
	if err := json.Unmarshal(raw, &restore); err != nil {
		return nil, err
	}
	policy := &combat.ActivityPolicy{LockCharacterSwitch: quest.Required, GuardStage: stage}
	if bounded {
		policy.Bounds = quest.Area.MotionBounds()
	}
	policy.Revision, err = quests.ReadRevision(ctx, s.Store.DB(), profile.AccountID)
	if err != nil {
		return nil, err
	}
	if policy.Bounds != nil && (restore.Spawn == nil || !policy.Bounds.ContainsPosition(restore.Spawn.X, restore.SpawnY, restore.Spawn.Z)) {
		var spawn spatial.Point
		if quest.Required {
			spawn = spatial.Point(save.Position)
		} else if step := quest.Steps[index]; step.Reach != nil {
			spawn = step.Reach.Position
		} else if step.Interaction != nil {
			spawn = step.Interaction.Position
		} else {
			point, found := s.taskRevivalPoint(quest, room.Mode)
			if !found {
				return nil, errQuestActivity
			}
			spawn = point.SpatialPoint()
		}
		if !policy.Bounds.ContainsPosition(spawn.X, spawn.Y, spawn.Z) || !s.layouts[room.Mode].ValidDungeonPosition(spawn) {
			return nil, errQuestActivity
		}
		restore.Spawn, restore.SpawnY = &combat.SpawnPosition{X: spawn.X, Z: spawn.Z}, spawn.Y
	}
	restore.Activity = policy
	return json.Marshal(restore)
}

func (s *Service) prepareQuestVariant(ctx context.Context, account, key string, attempt int64, enter bool) (map[string]quests.Cursor, error) {
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (map[string]quests.Cursor, error) {
		if err := identity.LockAccounts(ctx, tx, account); err != nil {
			return nil, err
		}
		if err := quests.LockProgressTx(ctx, tx, account); err != nil {
			return nil, err
		}
		if err := s.progression.CheckQuestEntryTx(ctx, tx, account, key); err != nil {
			return nil, err
		}
		cursors, err := quests.ReadCursors(ctx, tx, account)
		if err != nil {
			return nil, err
		}
		cursor := cursors[key]
		active, entered := s.quests.Entered(cursors)
		if cursor.Key == "" || cursor.Completed || entered && active.Key != key {
			return nil, errQuestActivity
		}
		if cursor.Attempt != attempt {
			return nil, errQuestAttempt
		}
		quest, found := s.quests.Find(key)
		if !found || quest.RoomVariant == "" {
			return nil, postgres.ErrNotFound
		}
		if !quest.IsVariantStep(cursor) || quest.EntryTrigger() == quests.EnterInteract && !cursor.EntryAuthorized ||
			(quest.Kind == "main" || quest.Dungeon != nil) && !cursor.Entered {
			return nil, quests.ErrEntry
		}
		if enter && !cursor.Entered {
			if err := s.requireDungeonSlotAvailableTx(ctx, tx, account, "", ""); err != nil {
				return nil, err
			}
		}
		if step := quest.Steps[quest.StepIndex(cursor.Step)]; step.DungeonClear && len(step.RequiredItems) != 0 {
			writer, err := backpack.LockTx(ctx, tx, account)
			if err != nil {
				return nil, err
			}
			if err := quests.CheckStepItems(ctx, tx, writer, s.inventory, account, quest, step); err != nil {
				return nil, err
			}
		}
		if s.worldPolicies[quest.RoomVariant].RecordChanges {
			if err := createQuestWorld(ctx, tx, account, quest, &cursor); err != nil {
				return nil, err
			}
		}
		if enter {
			if err := s.recordQuestOrigin(ctx, tx, account, &cursor); err != nil {
				return nil, err
			}
		}
		if enter && !cursor.Entered {
			if err := quests.ParticipateTx(ctx, tx, account, key, true); err != nil {
				return nil, err
			}
			if err := quests.AdvanceRevisionTx(ctx, tx, account); err != nil {
				return nil, err
			}
			cursor.Entered, cursor.EntryAuthorized = true, true
		}
		cursors[key] = cursor
		return cursors, nil
	})
}
