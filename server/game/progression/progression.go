package progression

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const (
	MaxExperience  = 1_000_000_000_000
	MaxPlayerLevel = 60
	MaxWorldLevel  = exploration.MaxWorldLevel
)

var breakthroughLevels = [...]int{10, 20, 30, 40, 45, 50, 55}

func BreakthroughLevels() [7]int { return breakthroughLevels }

var (
	ErrWorldLevelLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_level_locked",
		Message: "the selected world level is outside the unlocked range"}
	ErrWorldLevelCooldown = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_level_cooldown",
		Message: "the world level can be changed again after the cooldown"}
	ErrWorldLevelVisitors = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_level_visitors_present",
		Message: "wait for the other players to leave the world"}
	ErrBreakthroughLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "player_breakthrough_locked",
		Message: "the account has not reached the prerequisites for this level breakthrough"}
)

type Rules struct {
	ExperienceThresholds []int64            `json:"experience_thresholds"`
	BreakthroughQuests   map[int]string     `json:"breakthrough_quests"`
	Overflow             ExperienceOverflow `json:"overflow"`
}

type ExperienceOverflow struct {
	Currency            string `json:"currency"`
	ExperiencePerCredit int64  `json:"experience_per_credit"`
}

func DefaultBreakthroughKey(level int) string {
	return fmt.Sprintf("level-breakthrough-%d", level)
}

func DefaultRules() Rules {
	rules := Rules{
		ExperienceThresholds: make([]int64, MaxPlayerLevel),
		BreakthroughQuests:   make(map[int]string, len(breakthroughLevels)),
		Overflow:             ExperienceOverflow{Currency: "player-exchange", ExperiencePerCredit: 1},
	}
	for i := range rules.ExperienceThresholds {
		rules.ExperienceThresholds[i] = 25 * int64(i) * int64(i+3)
	}
	for _, level := range breakthroughLevels {
		rules.BreakthroughQuests[level] = DefaultBreakthroughKey(level)
	}
	return rules
}

func (rules Rules) Clone() Rules {
	rules.ExperienceThresholds = slices.Clone(rules.ExperienceThresholds)
	rules.BreakthroughQuests = maps.Clone(rules.BreakthroughQuests)
	return rules
}

func Resolve(config *Rules) (Rules, error) {
	rules := DefaultRules()
	if config != nil {
		if config.ExperienceThresholds != nil {
			rules.ExperienceThresholds = slices.Clone(config.ExperienceThresholds)
		}
		if config.BreakthroughQuests != nil {
			rules.BreakthroughQuests = maps.Clone(config.BreakthroughQuests)
		}
		if config.Overflow != (ExperienceOverflow{}) {
			rules.Overflow = config.Overflow
		}
	}
	thresholds := rules.ExperienceThresholds
	if len(thresholds) != MaxPlayerLevel || thresholds[0] != 0 || thresholds[len(thresholds)-1] > MaxExperience ||
		len(rules.BreakthroughQuests) != len(breakthroughLevels) || !assets.ValidCurrency(rules.Overflow.Currency) ||
		rules.Overflow.ExperiencePerCredit < 1 || rules.Overflow.ExperiencePerCredit > MaxExperience {
		return Rules{}, fmt.Errorf("invalid player experience curve, breakthrough quests or overflow conversion")
	}
	for i := 1; i < len(thresholds); i++ {
		if thresholds[i] <= thresholds[i-1] {
			return Rules{}, fmt.Errorf("player experience thresholds must increase")
		}
	}
	seen := make(map[string]bool, len(breakthroughLevels))
	for _, level := range breakthroughLevels {
		key := rules.BreakthroughQuests[level]
		if !keys.Valid(key, 64) || seen[key] {
			return Rules{}, fmt.Errorf("invalid or repeated level %d breakthrough quest", level)
		}
		seen[key] = true
	}
	return rules, nil
}

func (rules Rules) PlayerLevel(experience int64, unlocked int) int {
	level := LevelAt(rules.ExperienceThresholds, experience)
	if unlocked >= 1 && unlocked < MaxWorldLevel {
		level = min(level, breakthroughLevels[unlocked-1]-1)
	}
	return level
}

func LevelAt[T ~int | ~int64](thresholds []T, value T) int {
	rank, exact := slices.BinarySearch(thresholds, value)
	if exact {
		rank++
	}
	return max(1, rank)
}

func (rules Rules) BreakthroughRank(quest string) int {
	for i, level := range breakthroughLevels {
		if rules.BreakthroughQuests[level] == quest {
			return i + 2
		}
	}
	return 0
}

func (rules Rules) canStartBreakthrough(experience int64, unlocked, target int) bool {
	return target == 0 || target <= unlocked ||
		target == unlocked+1 && experience >= rules.ExperienceThresholds[breakthroughLevels[target-2]-1]
}

func (rules Rules) QuestBreakthrough(quest string, experience int64, unlocked int) (level int, ready bool) {
	rank := rules.BreakthroughRank(quest)
	if rank == 0 {
		return 0, true
	}
	return breakthroughLevels[rank-2], rules.canStartBreakthrough(experience, unlocked, rank)
}

func (rules Rules) CheckQuestEntryTx(ctx context.Context, tx *sql.Tx, account, quest string) error {
	target := rules.BreakthroughRank(quest)
	if target == 0 {
		return nil
	}
	var experience int64
	var unlocked int
	if err := tx.QueryRowContext(ctx, "SELECT player_experience,unlocked_world_level FROM player_saves WHERE account_id=$1",
		account).Scan(&experience, &unlocked); err != nil {
		return err
	}
	if !rules.canStartBreakthrough(experience, unlocked, target) {
		return ErrBreakthroughLocked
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

func (progress WorldProgress) ValidArchive() bool {
	return progress.PlayerLevel == 0 && progress.PlayerExperience >= 0 && progress.PlayerExperience <= MaxExperience &&
		progress.UnlockedWorldLevel >= 1 && progress.UnlockedWorldLevel <= MaxWorldLevel &&
		progress.WorldLevel >= max(1, progress.UnlockedWorldLevel-1) && progress.WorldLevel <= progress.UnlockedWorldLevel &&
		(progress.WorldChangeAfter == nil || !progress.WorldChangeAfter.IsZero())
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (rules Rules) ReadLevel(ctx context.Context, db rowReader, account string) (int, error) {
	var experience int64
	var unlocked int
	err := db.QueryRowContext(ctx, "SELECT player_experience,unlocked_world_level FROM player_saves WHERE account_id=$1", account).
		Scan(&experience, &unlocked)
	if err != nil {
		return 0, err
	}
	return rules.PlayerLevel(experience, unlocked), nil
}

func ReadOverflow(ctx context.Context, db rowReader, account string) (int64, error) {
	var remainder int64
	err := db.QueryRowContext(ctx, "SELECT overflow_experience FROM player_saves WHERE account_id=$1", account).Scan(&remainder)
	return remainder, err
}

func (rules Rules) ImportTx(ctx context.Context, tx *sql.Tx, account string, saved WorldProgress, remainder int64, milestones []LevelMilestone) error {
	if !rules.ValidLevelMilestones(saved, milestones) {
		return postgres.ErrInvalid
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET player_experience=$2,world_level=$3,unlocked_world_level=$4,
		world_change_after=$5,overflow_experience=$6,world_level_revision=world_level_revision+1 WHERE account_id=$1`,
		account, saved.PlayerExperience, saved.WorldLevel, saved.UnlockedWorldLevel, saved.WorldChangeAfter, remainder)
	if err != nil {
		return err
	}
	return restoreLevelMilestones(ctx, tx, account, milestones)
}

type Advance struct {
	PriorLevel, Level int
	Credits           assets.WalletBalances
}

// ApplyExperienceTx advances account progress and returns the currency
// generated by that advance for inclusion in the caller's reward.
func (rules Rules) ApplyExperienceTx(ctx context.Context, tx *sql.Tx, account string, amount int64, breakthrough int) (Advance, error) {
	if amount == 0 && breakthrough == 0 {
		return Advance{}, nil
	}
	if amount < 0 || amount > MaxExperience {
		return Advance{}, postgres.ErrInvalid
	}
	var experience, remainder int64
	var unlocked int
	err := tx.QueryRowContext(ctx, `SELECT player_experience,unlocked_world_level,overflow_experience FROM player_saves
		WHERE account_id=$1 FOR NO KEY UPDATE`, account).Scan(&experience, &unlocked, &remainder)
	if err != nil {
		return Advance{}, err
	}
	if !rules.canStartBreakthrough(experience, unlocked, breakthrough) {
		return Advance{}, ErrBreakthroughLocked
	}
	latest := max(unlocked, breakthrough)
	previousLevel := rules.PlayerLevel(experience, unlocked)
	experience += amount
	cap := rules.ExperienceThresholds[MaxPlayerLevel-1]
	var credits assets.WalletBalances
	if latest == MaxWorldLevel && experience >= cap {
		overflow := rules.Overflow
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
		WHERE account_id=$1`, account, min(MaxExperience, experience), latest, remainder)
	if err != nil {
		return Advance{}, err
	}
	level := rules.PlayerLevel(experience, latest)
	if level > previousLevel {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_level_milestones (account_id,level,reached_at)
			VALUES ($1,$2,clock_timestamp()) ON CONFLICT DO NOTHING`, account, level); err != nil {
			return Advance{}, err
		}
	}
	return Advance{PriorLevel: previousLevel, Level: level, Credits: credits}, nil
}

func (rules Rules) ChangeWorldLevelTx(ctx context.Context, tx *sql.Tx, account string, desired int,
	requireNoGuests func(context.Context, *sql.Tx, string, []string) error) (WorldProgress, error) {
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
	progress.PlayerLevel = rules.PlayerLevel(progress.PlayerExperience, progress.UnlockedWorldLevel)
	if desired == progress.WorldLevel {
		return progress, nil
	}
	if desired != progress.UnlockedWorldLevel && desired != max(1, progress.UnlockedWorldLevel-1) {
		return WorldProgress{}, ErrWorldLevelLocked
	}
	if cooling {
		return WorldProgress{}, ErrWorldLevelCooldown
	}
	if err := requireNoGuests(ctx, tx, account, worlds); err != nil {
		return WorldProgress{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE player_saves SET world_level=$2,world_change_after=clock_timestamp()+interval '24 hours',
		world_level_revision=world_level_revision+1
		WHERE account_id=$1 RETURNING world_level,world_change_after`, account, desired).Scan(&progress.WorldLevel, &progress.WorldChangeAfter)
	return progress, err
}
