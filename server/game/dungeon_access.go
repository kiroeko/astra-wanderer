package game

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var (
	errDungeonLocked = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "dungeon_locked", Message: "unlock the dungeon before entering"}
	errDungeonQuota  = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_reward_quota", Message: "the dungeon reward quota has been used"}
	errDungeonClosed = &httpapi.HTTPError{Status: http.StatusConflict, Code: "activity_closed", Message: "this activity is closed to new entries"}
)

// ValidateDungeonMatchMember applies gameplay rules to both the activity
// entry point and the platform's authenticated matchmaking entry point.
func (s *Service) ValidateDungeonMatchMember(ctx context.Context, mode string, anchor characters.Profile) error {
	activity, ok := s.activity(mode)
	if !ok || activity.Dungeon == nil {
		return nil
	}
	db := s.Store.DB()
	save, err := readPlayerSave(ctx, db, anchor.AccountID)
	if err != nil {
		return err
	}
	if save.ProtagonistID != anchor.ID {
		return identity.ErrForbidden
	}
	at := time.Now()
	if !activity.Dungeon.Schedule.Allows(at) {
		return errDungeonClosed
	}
	return s.checkDungeonMember(ctx, db, activity, anchor.AccountID, at)
}

type dungeonReader interface {
	worldStateReader
	questReader
}

func (s *Service) checkDungeonMember(ctx context.Context, db dungeonReader, activity Activity, account string, at time.Time) error {
	if err := s.requireDungeonQuestProgress(ctx, db, account); err != nil {
		return err
	}
	allowed, err := s.dungeonUnlocked(ctx, db, activity, account)
	if err != nil {
		return err
	}
	if !allowed {
		return errDungeonLocked
	}
	if quota := activity.Dungeon.Quota; quota != nil {
		var used uint32
		err := db.QueryRowContext(ctx, `SELECT claims FROM dungeon_reward_usage WHERE account_id=$1 AND activity_key=$2 AND period=$3`,
			account, activity.Key, activity.dungeonPeriod(at)).Scan(&used)
		if err != nil && !postgres.IsMissing(err) {
			return err
		}
		if used >= quota.Count {
			return errDungeonQuota
		}
	}
	return nil
}

func (s *Service) dungeonUnlocked(ctx context.Context, db dungeonReader, activity Activity, account string) (bool, error) {
	rule := activity.Dungeon.Unlock
	if rule == nil {
		return true, nil
	}
	var unlocked bool
	if rule.Quest != "" {
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM player_quests WHERE account_id=$1 AND quest_key=$2 AND completed)`,
			account, rule.Quest).Scan(&unlocked)
		return unlocked, err
	}
	if rule.Objective != "" {
		objective, found := s.objectives.find(rule.Objective)
		if !found {
			return false, nil
		}
		tally, err := readObjectiveTally(ctx, db, account, objective.Key)
		if err != nil {
			return false, err
		}
		return s.objectiveCompleted(ctx, db, account, objective, tally)
	}
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dungeon_unlocks WHERE account_id=$1 AND activity_key=$2)`,
		account, activity.Key).Scan(&unlocked)
	return unlocked, err
}

func (a Activity) dungeonPeriod(at time.Time) string {
	at = at.UTC()
	switch a.Dungeon.Quota.Reset {
	case "daily":
		return "daily:" + at.Format(time.DateOnly)
	case "weekly":
		year, week := at.ISOWeek()
		return fmt.Sprintf("weekly:%04d-%02d", year, week)
	case "event":
		return "event:" + a.Dungeon.Schedule.OpensAt.UTC().Format(time.RFC3339Nano)
	default:
		return "total"
	}
}

func (a Activity) spendDungeonClaim(ctx context.Context, tx *sql.Tx, account string, at time.Time) error {
	if a.Dungeon.Quota == nil {
		return nil
	}
	var claims uint32
	err := tx.QueryRowContext(ctx, `INSERT INTO dungeon_reward_usage AS usage(account_id,activity_key,period,claims)
		VALUES ($1,$2,$3,1) ON CONFLICT (account_id,activity_key,period) DO UPDATE SET claims=usage.claims+1
		WHERE usage.claims<$4 RETURNING claims`, account, a.Key, a.dungeonPeriod(at), a.Dungeon.Quota.Count).Scan(&claims)
	if postgres.IsMissing(err) {
		return errDungeonQuota
	}
	return err
}

func (s *Service) unlockDungeon(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	activity, found := s.activity(r.PathValue("activity"))
	if !found || activity.Dungeon == nil {
		return postgres.ErrNotFound
	}
	ctx := r.Context()
	save, err := readPlayerSave(ctx, s.Store.DB(), user.ID)
	if err != nil {
		return err
	}
	rule := activity.Dungeon.Unlock
	if rule == nil || rule.Quest != "" || rule.Objective != "" {
		unlocked, err := s.dungeonUnlocked(ctx, s.Store.DB(), activity, user.ID)
		return httpjson.OK(w, map[string]bool{"unlocked": unlocked}, err)
	}
	run := func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO dungeon_unlocks(account_id,activity_key)
			VALUES ($1,$2) ON CONFLICT DO NOTHING`, user.ID, activity.Key)
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		if rows == 0 || err != nil || rule.Cost == nil {
			return err
		}
		writer, err := assets.LockOwnedActiveCharacterTx(ctx, tx, user.ID, save.ProtagonistID)
		if err != nil {
			return err
		}
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(user.ID+"/"+activity.Key)))
		spent, err := writer.Spend(ctx, assets.GoldCurrency, "dungeon-unlock", key, rule.Cost.Currencies, rule.Cost.Item)
		if err == nil && !spent {
			err = errDungeonRewardCost
		}
		return err
	}
	if rule.Entrance != "" {
		entrance, _ := activity.Dungeon.Entrance(rule.Entrance)
		err = s.withDungeonEntrance(ctx, r.PathValue("room"), user, save.ProtagonistID, entrance, func(tx *sql.Tx, _ ExplorationSeat) error {
			return run(tx)
		})
	} else {
		if r.PathValue("room") != "" {
			return postgres.ErrInvalid
		}
		_, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if err := lockFormationUser(ctx, tx, user); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, run(tx)
		})
	}
	return httpjson.OK(w, map[string]bool{"unlocked": true}, err)
}
