package game

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (start PlayerStart) WithProgression(config *progression.Rules) (PlayerStart, error) {
	rules, err := progression.Resolve(config)
	if err != nil {
		return PlayerStart{}, err
	}
	start.quests = slices.Clone(start.quests)
	for _, level := range progression.BreakthroughLevels() {
		key := rules.BreakthroughQuests[level]
		quest, found := start.quests.Find(key)
		if !found && key == progression.DefaultBreakthroughKey(level) && start.mode != "" {
			quest = quests.Definition{Key: key, Name: fmt.Sprintf("%d 级突破", level), Kind: "side",
				Steps: []quests.Step{{Key: "camp", Text: "在指定地点确认等级突破", Mode: start.mode,
					Reach: &quests.Reach{Position: spatial.Point(start.position), Radius: 500}}}}
			start.quests = append(start.quests, quest)
			found = true
		}
		if !found || quest.AutoAccept || quest.EntryTrigger() == quests.EnterOnAccept {
			return PlayerStart{}, fmt.Errorf("level %d breakthrough requires a quest entered from the world", level)
		}
	}
	start.progression = rules
	return start, nil
}

func (s *Service) checkBreakthroughWorld(ctx context.Context, tx *sql.Tx, account string, member RoomObservation) error {
	if !member.Personal || member.Owner != account || member.WorldID == "" {
		return quests.ErrEntry
	}
	world, err := scene.ReadMainWorld(ctx, tx, account, member.WorldID)
	if postgres.IsMissing(err) {
		return quests.ErrEntry
	}
	if err != nil {
		return err
	}
	layout := s.layouts[member.Mode]
	if member.Mode != world.Mode && (layout == nil || layout.Parent != world.Mode) {
		return quests.ErrEntry
	}
	return s.requireWorldsWithoutGuests(ctx, tx, account, []string{world.ID})
}

func (s *Service) requireWorldsWithoutGuests(ctx context.Context, tx *sql.Tx, owner string, worlds []string) error {
	if s.HasWorldGuests == nil {
		return progression.ErrWorldLevelVisitors
	}
	for _, world := range worlds {
		occupied, err := s.HasWorldGuests(ctx, tx, world, owner)
		if err != nil {
			return err
		}
		if occupied {
			return progression.ErrWorldLevelVisitors
		}
	}
	return nil
}

func (s *Service) awardPlayerExperience(ctx context.Context, tx *sql.Tx, account, receipt string, amount int64) error {
	if amount == 0 {
		return nil
	}
	writer, err := backpack.LockTx(ctx, tx, account)
	if err != nil {
		return err
	}
	credits, err := s.applyPlayerExperience(ctx, tx, account, amount, 0)
	if err != nil || len(credits) == 0 {
		return err
	}
	_, err = writer.Deliver(ctx, assets.GoldCurrency, "player-xp", receipt, assets.RewardBundle{Currencies: credits})
	return err
}

func (s *Service) putWorldLevel(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Level int `json:"level"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || input.Level < 1 || input.Level > progression.MaxWorldLevel {
		return httpjson.ErrInvalid
	}
	ctx := r.Context()
	progress, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (progression.WorldProgress, error) {
		if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
			return progression.WorldProgress{}, err
		}
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return progression.WorldProgress{}, err
		}
		return s.changeWorldLevelTx(ctx, tx, user.ID, input.Level)
	})
	if err == nil {
		s.publishWorldCombatRank(ctx, user.ID)
	}
	return httpjson.OK(w, progress, err)
}

// applyPlayerExperience combines rank, multiplayer unlock, and objective
// advancement in the same transaction as the enclosing reward.
func (s *Service) applyPlayerExperience(ctx context.Context, tx *sql.Tx, account string, amount int64, breakthrough int) (assets.WalletBalances, error) {
	if amount == 0 && breakthrough == 0 {
		return nil, nil
	}
	change, err := s.progression.ApplyExperienceTx(ctx, tx, account, amount, breakthrough)
	if err != nil {
		return nil, err
	}
	if change.PriorLevel < multiplayerUnlockLevel && change.Level >= multiplayerUnlockLevel {
		if err := worlds.UnlockOwnerVisitsTx(ctx, tx, account); err != nil {
			return nil, err
		}
	}
	return change.Credits, s.objectives.RecordStateTx(ctx, tx, account, objectives.PlayerLevel, change.Level)
}

func (s *Service) changeWorldLevelTx(ctx context.Context, tx *sql.Tx, account string, desired int) (progression.WorldProgress, error) {
	return s.progression.ChangeWorldLevelTx(ctx, tx, account, desired, s.requireWorldsWithoutGuests)
}
