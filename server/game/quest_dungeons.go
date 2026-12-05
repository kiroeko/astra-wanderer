package game

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// An empty character retires a failed run; the quest stays at its dungeon step.
type questDungeonOutcome struct {
	Character string `json:"character,omitempty"`
}

func (s *Service) questDungeon(mode string) (QuestDefinition, bool) {
	for _, quest := range s.quests {
		if quest.Dungeon != nil && quest.RoomVariant == mode {
			return quest, true
		}
	}
	return QuestDefinition{}, false
}

func (s *Service) dungeonRule(mode string) *DungeonRule {
	if activity, found := s.activity(mode); found && activity.Dungeon != nil {
		return activity.Dungeon
	}
	quest, _ := s.questDungeon(mode)
	return quest.Dungeon
}

func (s *Service) applyQuestDungeonOutcome(ctx context.Context, tx *sql.Tx, saved worlds.Snapshot,
	event exploration.GuardRewards, result questDungeonOutcome) (bool, error) {
	quest, found := s.questDungeon(event.MapKey)
	if !found || saved.ID != event.WorldID {
		return false, postgres.ErrInvalid
	}
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT account_id FROM player_quests WHERE world_id=$1 AND quest_key=$2`, saved.ID, quest.Key).Scan(&owner)
	if postgres.IsMissing(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := identity.LockAccounts(ctx, tx, owner); err != nil {
		if postgres.IsMissing(err) {
			return false, nil
		}
		return false, err
	}
	var writer assets.Writer
	if result.Character != "" {
		if _, err := characters.ReadOwned(ctx, tx, owner, result.Character); err != nil {
			if postgres.IsMissing(err) {
				return false, nil
			}
			return false, err
		}
		if s.questUsesBackpack(quest) {
			var err error
			writer, err = backpack.LockTx(ctx, tx, owner)
			if err != nil {
				return false, err
			}
		}
	}
	if err := lockQuestProgress(ctx, tx, owner); err != nil {
		return false, err
	}
	cursor, err := readQuestCursor(ctx, tx, owner, quest.Key)
	if postgres.IsMissing(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	index := quest.stepIndex(cursor.Step)
	if !cursor.Entered || cursor.Completed || cursor.WorldID != saved.ID || index < 0 || !quest.Steps[index].DungeonClear {
		return false, nil
	}
	member := RoomObservation{ID: event.Room, Mode: event.MapKey, WorldID: saved.ID, Owner: owner, Personal: true}
	if result.Character != "" {
		_, err = s.advanceQuest(ctx, tx, writer, owner, cursor.Step, completeQuestDungeon, member, quest, cursor, "")
		if err != nil && !errors.Is(err, errQuestItemsMissing) {
			return false, err
		}
	}
	if result.Character == "" || errors.Is(err, errQuestItemsMissing) {
		if err := retireQuestWorld(ctx, tx, owner, cursor); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE player_quests SET retry_room_id=$3 WHERE account_id=$1 AND quest_key=$2`, owner, quest.Key, event.Room); err != nil {
			return false, err
		}
	} else {
		if err := s.objectives.RecordTx(ctx, tx, objectives.Event{Kind: objectives.DungeonCleared, Map: member.Mode,
			Key: event.DefeatKey(0), At: event.OccurredAt, Account: owner}); err != nil {
			return false, err
		}
	}
	_, err = saveQuestRoomProjection(ctx, tx, member, owner, combat.ActivityPolicy{}, true, nil)
	return err == nil, err
}
