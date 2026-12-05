package game

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const (
	maxPlayerExperience = 1_000_000_000_000
	maxPlayerLevel      = 60
	maxWorldLevel       = exploration.MaxWorldLevel
)

var breakthroughLevels = [...]int{10, 20, 30, 40, 45, 50, 55}

var (
	errWorldLevelLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_level_locked",
		Message: "the selected world level is outside the unlocked range"}
	errWorldLevelCooldown = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_level_cooldown",
		Message: "the world level can be changed again after the cooldown"}
	errWorldLevelVisitors = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_level_visitors_present",
		Message: "wait for the other players to leave the world"}
	errBreakthroughLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "player_breakthrough_locked",
		Message: "the account has not reached the prerequisites for this level breakthrough"}
)

type PlayerProgressRules struct {
	ExperienceThresholds []int64                  `json:"experience_thresholds"`
	BreakthroughQuests   map[int]string           `json:"breakthrough_quests"`
	Overflow             PlayerExperienceOverflow `json:"overflow"`
}

type PlayerExperienceOverflow struct {
	Currency            string `json:"currency"`
	ExperiencePerCredit int64  `json:"experience_per_credit"`
}

func defaultBreakthroughKey(level int) string {
	return fmt.Sprintf("level-breakthrough-%d", level)
}

func DefaultPlayerProgressRules() PlayerProgressRules {
	rules := PlayerProgressRules{
		ExperienceThresholds: make([]int64, maxPlayerLevel),
		BreakthroughQuests:   make(map[int]string, len(breakthroughLevels)),
		Overflow:             PlayerExperienceOverflow{Currency: "player-exchange", ExperiencePerCredit: 1},
	}
	for i := range rules.ExperienceThresholds {
		rules.ExperienceThresholds[i] = 25 * int64(i) * int64(i+3)
	}
	for _, level := range breakthroughLevels {
		rules.BreakthroughQuests[level] = defaultBreakthroughKey(level)
	}
	return rules
}

func (rules PlayerProgressRules) clone() PlayerProgressRules {
	rules.ExperienceThresholds = slices.Clone(rules.ExperienceThresholds)
	rules.BreakthroughQuests = maps.Clone(rules.BreakthroughQuests)
	return rules
}

func (start PlayerStart) WithProgression(config *PlayerProgressRules) (PlayerStart, error) {
	rules := DefaultPlayerProgressRules()
	if config != nil {
		if config.ExperienceThresholds != nil {
			rules.ExperienceThresholds = slices.Clone(config.ExperienceThresholds)
		}
		if config.BreakthroughQuests != nil {
			rules.BreakthroughQuests = maps.Clone(config.BreakthroughQuests)
		}
		if config.Overflow != (PlayerExperienceOverflow{}) {
			rules.Overflow = config.Overflow
		}
	}
	thresholds := rules.ExperienceThresholds
	if len(thresholds) != maxPlayerLevel || thresholds[0] != 0 || thresholds[len(thresholds)-1] > maxPlayerExperience ||
		len(rules.BreakthroughQuests) != len(breakthroughLevels) || !assets.ValidCurrency(rules.Overflow.Currency) ||
		rules.Overflow.ExperiencePerCredit < 1 || rules.Overflow.ExperiencePerCredit > maxPlayerExperience {
		return PlayerStart{}, fmt.Errorf("invalid player experience curve, breakthrough quests or overflow conversion")
	}
	for i := 1; i < len(thresholds); i++ {
		if thresholds[i] <= thresholds[i-1] {
			return PlayerStart{}, fmt.Errorf("player experience thresholds must increase")
		}
	}
	seen := make(map[string]bool, len(breakthroughLevels))
	start.quests = slices.Clone(start.quests)
	for _, level := range breakthroughLevels {
		key := rules.BreakthroughQuests[level]
		if !keys.Valid(key, 64) || seen[key] {
			return PlayerStart{}, fmt.Errorf("invalid or repeated level %d breakthrough quest", level)
		}
		seen[key] = true
		quest, found := start.quests.find(key)
		if !found && key == defaultBreakthroughKey(level) && start.mode != "" {
			quest = QuestDefinition{Key: key, Name: fmt.Sprintf("%d 级突破", level), Kind: "side",
				Steps: []QuestStep{{Key: "camp", Text: "在指定地点确认等级突破", Mode: start.mode,
					Reach: &QuestReach{Position: spatial.Point(start.position), Radius: 500}}}}
			start.quests = append(start.quests, quest)
			found = true
		}
		if !found || quest.AutoAccept || quest.entryTrigger() == questEnterOnAccept {
			return PlayerStart{}, fmt.Errorf("level %d breakthrough requires a quest entered from the world", level)
		}
	}
	start.progression = rules
	return start, nil
}

func (rules PlayerProgressRules) playerLevel(experience int64, unlocked int) int {
	level := unlockedRank(rules.ExperienceThresholds, experience)
	if unlocked >= 1 && unlocked < maxWorldLevel {
		level = min(level, breakthroughLevels[unlocked-1]-1)
	}
	return level
}

func unlockedRank[T ~int | ~int64](thresholds []T, value T) int {
	rank, exact := slices.BinarySearch(thresholds, value)
	if exact {
		rank++
	}
	return max(1, rank)
}

func (rules PlayerProgressRules) breakthroughRank(quest string) int {
	for i, level := range breakthroughLevels {
		if rules.BreakthroughQuests[level] == quest {
			return i + 2
		}
	}
	return 0
}

func (rules PlayerProgressRules) canStartBreakthrough(experience int64, unlocked, target int) bool {
	return target == 0 || target <= unlocked ||
		target == unlocked+1 && experience >= rules.ExperienceThresholds[breakthroughLevels[target-2]-1]
}

func (s *Service) checkBreakthrough(ctx context.Context, tx *sql.Tx, account, quest string) error {
	target := s.progression.breakthroughRank(quest)
	if target == 0 {
		return nil
	}
	var experience int64
	var unlocked int
	if err := tx.QueryRowContext(ctx, "SELECT player_experience,unlocked_world_level FROM player_saves WHERE account_id=$1",
		account).Scan(&experience, &unlocked); err != nil {
		return err
	}
	if !s.progression.canStartBreakthrough(experience, unlocked, target) {
		return errBreakthroughLocked
	}
	return nil
}

func (s *Service) checkBreakthroughWorld(ctx context.Context, tx *sql.Tx, account string, member RoomObservation) error {
	if !member.Personal || member.Owner != account || member.WorldID == "" {
		return errQuestEntry
	}
	world, err := readMainWorld(ctx, tx, account, member.WorldID)
	if postgres.IsMissing(err) {
		return errQuestEntry
	}
	if err != nil {
		return err
	}
	layout := s.layouts[member.Mode]
	if member.Mode != world.Mode && (layout == nil || layout.Parent != world.Mode) {
		return errQuestEntry
	}
	return s.requireWorldsWithoutGuests(ctx, tx, account, []string{world.ID})
}

func (s *Service) requireWorldsWithoutGuests(ctx context.Context, tx *sql.Tx, owner string, worlds []string) error {
	if s.HasWorldGuests == nil {
		return errWorldLevelVisitors
	}
	for _, world := range worlds {
		occupied, err := s.HasWorldGuests(ctx, tx, world, owner)
		if err != nil {
			return err
		}
		if occupied {
			return errWorldLevelVisitors
		}
	}
	return nil
}

type WorldProgress struct {
	PlayerExperience   int64      `json:"player_experience"`
	PlayerLevel        int        `json:"player_level,omitempty"`
	WorldLevel         int        `json:"world_level"`
	UnlockedWorldLevel int        `json:"unlocked_world_level"`
	WorldChangeAfter   *time.Time `json:"world_change_after,omitempty"`
}

func validArchivedPlayerRank(progress WorldProgress) bool {
	return progress.PlayerLevel == 0 && progress.PlayerExperience >= 0 && progress.PlayerExperience <= maxPlayerExperience &&
		progress.UnlockedWorldLevel >= 1 && progress.UnlockedWorldLevel <= maxWorldLevel &&
		progress.WorldLevel >= max(1, progress.UnlockedWorldLevel-1) && progress.WorldLevel <= progress.UnlockedWorldLevel &&
		(progress.WorldChangeAfter == nil || !progress.WorldChangeAfter.IsZero())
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

// applyPlayerExperience advances account progress and returns the currency
// generated by that advance for inclusion in the caller's reward.
func (s *Service) applyPlayerExperience(ctx context.Context, tx *sql.Tx, account string, amount int64, breakthrough int) (assets.WalletBalances, error) {
	if amount == 0 && breakthrough == 0 {
		return nil, nil
	}
	if amount < 0 || amount > maxPlayerExperience {
		return nil, postgres.ErrInvalid
	}
	var experience, remainder int64
	var unlocked int
	err := tx.QueryRowContext(ctx, `SELECT player_experience,unlocked_world_level,overflow_experience FROM player_saves
		WHERE account_id=$1 FOR NO KEY UPDATE`, account).Scan(&experience, &unlocked, &remainder)
	if err != nil {
		return nil, err
	}
	if !s.progression.canStartBreakthrough(experience, unlocked, breakthrough) {
		return nil, errBreakthroughLocked
	}
	latest := max(unlocked, breakthrough)
	previousLevel := s.progression.playerLevel(experience, unlocked)
	experience += amount
	cap := s.progression.ExperienceThresholds[maxPlayerLevel-1]
	var credits assets.WalletBalances
	if latest == maxWorldLevel && experience >= cap {
		overflow := s.progression.Overflow
		extra := experience - cap + remainder
		if converted := extra / overflow.ExperiencePerCredit; converted > 0 {
			credits = assets.WalletBalances{overflow.Currency: uint64(converted)}
		}
		experience, remainder = cap, extra%overflow.ExperiencePerCredit
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_saves SET player_experience=$2,overflow_experience=$4,
		unlocked_world_level=GREATEST(unlocked_world_level,$3),
		world_level=CASE WHEN unlocked_world_level<$3 THEN $3 ELSE world_level END,
		world_level_revision=world_level_revision+CASE WHEN unlocked_world_level<$3 THEN 1 ELSE 0 END,
		world_change_after=CASE WHEN unlocked_world_level<$3 THEN clock_timestamp()+interval '24 hours' ELSE world_change_after END
		WHERE account_id=$1`, account, min(maxPlayerExperience, experience), latest, remainder)
	if err != nil {
		return nil, err
	}
	level := s.progression.playerLevel(experience, latest)
	if previousLevel < multiplayerUnlockLevel && level >= multiplayerUnlockLevel {
		if err := worlds.UnlockOwnerVisitsTx(ctx, tx, account); err != nil {
			return nil, err
		}
	}
	return credits, s.objectives.RecordStateTx(ctx, tx, account, objectives.PlayerLevel, level)
}

func (s *Service) putWorldLevel(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Level int `json:"level"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || input.Level < 1 || input.Level > maxWorldLevel {
		return httpjson.ErrInvalid
	}
	ctx := r.Context()
	progress, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (WorldProgress, error) {
		if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
			return WorldProgress{}, err
		}
		if err := identity.LockGameSession(ctx, tx, user); err != nil {
			return WorldProgress{}, err
		}
		return s.changeWorldLevelTx(ctx, tx, user.ID, input.Level)
	})
	if err == nil {
		s.publishWorldCombatRank(ctx, user.ID)
	}
	return httpjson.OK(w, progress, err)
}

func (s *Service) changeWorldLevelTx(ctx context.Context, tx *sql.Tx, account string, desired int) (WorldProgress, error) {
	// Seat reservations take a share lock on their world. Lock the account's
	// permanent worlds before reading their occupancy and the save's rank.
	rows, err := tx.QueryContext(ctx, `SELECT w.id FROM player_main_worlds h
		JOIN world_states w ON w.id=h.world_id WHERE w.owner_id=$1 ORDER BY w.id FOR UPDATE OF w`, account)
	if err != nil {
		return WorldProgress{}, err
	}
	defer rows.Close()
	var worlds []string
	for rows.Next() {
		var world string
		if err := rows.Scan(&world); err != nil {
			return WorldProgress{}, err
		}
		worlds = append(worlds, world)
	}
	if err := rows.Err(); err != nil {
		return WorldProgress{}, err
	}
	if err := rows.Close(); err != nil {
		return WorldProgress{}, err
	}
	var progress WorldProgress
	var cooling bool
	err = tx.QueryRowContext(ctx, `SELECT player_experience,world_level,unlocked_world_level,world_change_after,
		COALESCE(world_change_after>clock_timestamp(),false) FROM player_saves WHERE account_id=$1 FOR NO KEY UPDATE`, account).
		Scan(&progress.PlayerExperience, &progress.WorldLevel, &progress.UnlockedWorldLevel, &progress.WorldChangeAfter, &cooling)
	if postgres.IsMissing(err) {
		return WorldProgress{}, postgres.ErrNotFound
	}
	if err != nil {
		return WorldProgress{}, err
	}
	progress.PlayerLevel = s.progression.playerLevel(progress.PlayerExperience, progress.UnlockedWorldLevel)
	if desired == progress.WorldLevel {
		return progress, nil
	}
	if desired != progress.UnlockedWorldLevel && desired != max(1, progress.UnlockedWorldLevel-1) {
		return WorldProgress{}, errWorldLevelLocked
	}
	if cooling {
		return WorldProgress{}, errWorldLevelCooldown
	}
	if err := s.requireWorldsWithoutGuests(ctx, tx, account, worlds); err != nil {
		return WorldProgress{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE player_saves SET world_level=$2,world_change_after=clock_timestamp()+interval '24 hours',
		world_level_revision=world_level_revision+1
		WHERE account_id=$1 RETURNING world_level,world_change_after`, account, desired).Scan(&progress.WorldLevel, &progress.WorldChangeAfter)
	return progress, err
}
