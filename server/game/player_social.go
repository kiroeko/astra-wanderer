package game

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const multiplayerUnlockLevel = 5

var (
	errFriendsLocked = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "friends_level_locked",
		Message: "the friend feature unlocks at player level 5"}
	errFriendRemovalInDungeon = &httpapi.HTTPError{Status: http.StatusConflict, Code: "friend_removal_in_dungeon",
		Message: "leave the dungeon to remove a friend"}
)

func (s *Service) checkMultiplayerUnlock(ctx context.Context, db quests.RowReader, account string) (bool, error) {
	var xp int64
	var unlocked int
	err := db.QueryRowContext(ctx, `SELECT player_experience,unlocked_world_level FROM player_saves
		WHERE account_id=$1`, account).Scan(&xp, &unlocked)
	if postgres.IsMissing(err) {
		return false, nil
	}
	return err == nil && s.progression.PlayerLevel(xp, unlocked) >= multiplayerUnlockLevel, err
}

func (s *Service) RequireFriendAccess(ctx context.Context, account string) error {
	unlocked, err := s.checkMultiplayerUnlock(ctx, s.Store.DB(), account)
	if err == nil && !unlocked {
		return errFriendsLocked
	}
	return err
}

func (s *Service) RequireFriendRemoval(ctx context.Context, tx *sql.Tx, account string) error {
	if s.HasDungeonSeat == nil {
		return nil
	}
	inDungeon, err := s.HasDungeonSeat(ctx, tx, account, "")
	if err == nil && inDungeon {
		return errFriendRemovalInDungeon
	}
	return err
}

func (s *Service) DungeonModes() []string {
	keys := make([]string, 0, len(s.activities))
	for _, activity := range s.activities {
		if activity.Dungeon != nil {
			keys = append(keys, activity.Key)
		}
	}
	for _, quest := range s.quests {
		if quest.Dungeon != nil && quest.RoomVariant != "" && !slices.Contains(keys, quest.RoomVariant) {
			keys = append(keys, quest.RoomVariant)
		}
	}
	return keys
}
