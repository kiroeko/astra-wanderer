package game

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var (
	errDungeonLocked = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "dungeon_locked", Message: "unlock the dungeon before entering"}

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
	quests.RowsReader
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
		used, err := dungeons.ClaimCount(ctx, db, account, activity.Key, activity.Dungeon.ClaimPeriod(at))
		if err != nil {
			return err
		}
		if used >= quota.Count {
			return dungeons.ErrQuota
		}
	}
	return nil
}

func (s *Service) dungeonUnlocked(ctx context.Context, db dungeonReader, activity Activity, account string) (bool, error) {
	rule := activity.Dungeon.Unlock
	if rule == nil {
		return true, nil
	}
	if rule.Quest != "" {
		return quests.Completed(ctx, db, account, rule.Quest)
	}
	if rule.Objective != "" {
		return s.objectives.Completed(ctx, db, account, rule.Objective, s.readObjectiveState)
	}
	return dungeons.Unlocked(ctx, db, account, activity.Key)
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
		return dungeons.UnlockTx(ctx, tx, user.ID, save.ProtagonistID, activity.Key, rule.Cost)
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
			if err := formations.LockSessionTx(ctx, tx, user); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, run(tx)
		})
	}
	return httpjson.OK(w, map[string]bool{"unlocked": true}, err)
}
