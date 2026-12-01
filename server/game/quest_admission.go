package game

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (s *Service) RetireEmptyRoom(room directory.CreateRoom) bool {
	if room.Personal {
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
	cursors, err := readQuestCursors(ctx, s.Store.DB(), profile.AccountID)
	if err != nil {
		return nil, err
	}
	for _, quest := range s.quests {
		cursor := cursors[quest.Key]
		if quest.RoomVariant == room.Mode {
			if cursor.Key == "" || cursor.Completed || room.Personal || !room.Unlisted || room.Owner != profile.AccountID {
				return nil, errQuestActivity
			}
			if !cursor.Entered {
				cursors, err = s.enterQuestVariant(ctx, profile.AccountID, quest.Key)
				if err != nil {
					return nil, err
				}
			}
		}
		if quest.Required && !cursor.Completed && !cursor.Entered {
			return nil, errQuestActivity
		}
	}
	quest, entered := s.quests.entered(cursors)
	raw, err = s.restorePlayerActor(ctx, room, profile, raw)
	if err != nil {
		return nil, err
	}
	if !entered {
		return raw, nil
	}
	cursor := cursors[quest.Key]
	index := quest.stepIndex(cursor.Step)
	if index < 0 {
		return nil, postgres.ErrConflict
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
	if quest.Area == nil {
		return raw, nil
	}
	var restore combat.PlayerProfile
	if err := json.Unmarshal(raw, &restore); err != nil {
		return nil, err
	}
	policy := &combat.ActivityPolicy{Bounds: quest.Area.motionBounds()}
	if err := s.Store.DB().QueryRowContext(ctx, `SELECT quest_revision FROM player_saves WHERE account_id=$1`, profile.AccountID).Scan(&policy.Revision); err != nil {
		return nil, err
	}
	if restore.Spawn == nil || !policy.Bounds.Contains(restore.Spawn.X, restore.Spawn.Z) {
		if quest.Required {
			restore.Spawn = &combat.SpawnPosition{X: save.Position.X, Z: save.Position.Z}
		} else if step := quest.Steps[index]; step.Reach != nil {
			restore.Spawn = &step.Reach.Position
		}
		if restore.Spawn == nil || !policy.Bounds.Contains(restore.Spawn.X, restore.Spawn.Z) {
			return nil, errQuestActivity
		}
	}
	restore.Activity = policy
	return json.Marshal(restore)
}

func (s *Service) enterQuestVariant(ctx context.Context, account, key string) (map[string]questCursor, error) {
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (map[string]questCursor, error) {
		if err := identity.LockAccounts(ctx, tx, account); err != nil {
			return nil, err
		}
		cursors, err := readQuestCursors(ctx, tx, account)
		if err != nil {
			return nil, err
		}
		cursor := cursors[key]
		active, entered := s.quests.entered(cursors)
		if cursor.Key == "" || cursor.Completed || entered && active.Key != key {
			return nil, errQuestActivity
		}
		if !cursor.Entered {
			if err := setQuestParticipation(ctx, tx, account, key, true); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET quest_revision=quest_revision+1 WHERE account_id=$1`, account); err != nil {
				return nil, err
			}
			cursor.Entered = true
			cursors[key] = cursor
		}
		return cursors, nil
	})
}
