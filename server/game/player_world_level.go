package game

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

const maxPlayerExperience = 1_000_000_000_000

var (
	errWorldLevelLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_level_locked",
		Message: "the selected world level is outside the unlocked range"}
	errWorldLevelCooldown = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_level_cooldown",
		Message: "the world level can be changed again after the cooldown"}
	errWorldLevelVisitors = &httpapi.HTTPError{Status: http.StatusConflict, Code: "world_level_visitors_present",
		Message: "wait for the other players to leave the world"}
)

type PlayerProgressRules struct {
	ExperienceThresholds []int64 `json:"experience_thresholds"`
	WorldUnlockLevels    []int   `json:"world_unlock_levels"`
}

func DefaultPlayerProgressRules() PlayerProgressRules {
	return PlayerProgressRules{
		ExperienceThresholds: []int64{0, 100, 250, 450, 700, 1_000, 1_400, 1_900, 2_500},
		WorldUnlockLevels:    []int{1, 3, 5, 7, 9},
	}
}

func (rules PlayerProgressRules) clone() PlayerProgressRules {
	return PlayerProgressRules{ExperienceThresholds: slices.Clone(rules.ExperienceThresholds),
		WorldUnlockLevels: slices.Clone(rules.WorldUnlockLevels)}
}

func (start PlayerStart) WithProgression(config *PlayerProgressRules) (PlayerStart, error) {
	rules := DefaultPlayerProgressRules()
	if config != nil {
		rules = config.clone()
	}
	thresholds, unlocks := rules.ExperienceThresholds, rules.WorldUnlockLevels
	if len(thresholds) == 0 || len(thresholds) > 256 || thresholds[0] != 0 || thresholds[len(thresholds)-1] > maxPlayerExperience ||
		len(unlocks) == 0 || len(unlocks) > len(thresholds) || unlocks[0] != 1 || unlocks[len(unlocks)-1] > len(thresholds) {
		return PlayerStart{}, fmt.Errorf("invalid player level thresholds or world level unlocks")
	}
	for i := 1; i < len(thresholds); i++ {
		if thresholds[i] <= thresholds[i-1] {
			return PlayerStart{}, fmt.Errorf("player experience thresholds must increase")
		}
	}
	for i := 1; i < len(unlocks); i++ {
		if unlocks[i] <= unlocks[i-1] {
			return PlayerStart{}, fmt.Errorf("world unlock levels must increase")
		}
	}
	start.progression = rules
	return start, nil
}

func (rules PlayerProgressRules) playerLevel(experience int64) int {
	return unlockedRank(rules.ExperienceThresholds, experience)
}

func unlockedRank[T ~int | ~int64](thresholds []T, value T) int {
	rank, exact := slices.BinarySearch(thresholds, value)
	if exact {
		rank++
	}
	return max(1, rank)
}

func (rules PlayerProgressRules) unlockWorldLevel(experience int64) int {
	return unlockedRank(rules.WorldUnlockLevels, rules.playerLevel(experience))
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
		progress.UnlockedWorldLevel >= 1 && progress.UnlockedWorldLevel <= 256 &&
		progress.WorldLevel >= max(1, progress.UnlockedWorldLevel-1) && progress.WorldLevel <= progress.UnlockedWorldLevel &&
		(progress.WorldChangeAfter == nil || !progress.WorldChangeAfter.IsZero())
}

func (s *Service) awardPlayerExperience(ctx context.Context, tx *sql.Tx, account string, amount int64) error {
	if amount == 0 {
		return nil
	}
	if amount < 0 || amount > maxPlayerExperience {
		return postgres.ErrInvalid
	}
	var experience int64
	var unlocked int
	err := tx.QueryRowContext(ctx, `SELECT player_experience,unlocked_world_level FROM player_saves
		WHERE account_id=$1 FOR NO KEY UPDATE`, account).Scan(&experience, &unlocked)
	if err != nil {
		return err
	}
	experience = min(maxPlayerExperience, experience+amount)
	latest := s.progression.unlockWorldLevel(experience)
	_, err = tx.ExecContext(ctx, `UPDATE player_saves SET player_experience=$2,
		unlocked_world_level=GREATEST(unlocked_world_level,$3),
		world_level=CASE WHEN unlocked_world_level<$3 THEN $3 ELSE world_level END,
		world_level_revision=world_level_revision+CASE WHEN unlocked_world_level<$3 THEN 1 ELSE 0 END,
		world_change_after=CASE WHEN unlocked_world_level<$3 THEN clock_timestamp()+interval '24 hours' ELSE world_change_after END
		WHERE account_id=$1`, account, experience, latest)
	return err
}

func (s *Service) putWorldLevel(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var input struct {
		Level int `json:"level"`
	}
	if err := httpjson.Read(w, r, &input); err != nil || input.Level < 1 || input.Level > 256 {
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
	progress.PlayerLevel = s.progression.playerLevel(progress.PlayerExperience)
	if desired == progress.WorldLevel {
		return progress, nil
	}
	if desired != progress.UnlockedWorldLevel && desired != max(1, progress.UnlockedWorldLevel-1) {
		return WorldProgress{}, errWorldLevelLocked
	}
	if cooling {
		return WorldProgress{}, errWorldLevelCooldown
	}
	if s.HasWorldGuests == nil {
		return WorldProgress{}, errWorldLevelVisitors
	}
	for _, world := range worlds {
		occupied, err := s.HasWorldGuests(ctx, tx, world, account)
		if err != nil {
			return WorldProgress{}, err
		}
		if occupied {
			return WorldProgress{}, errWorldLevelVisitors
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE player_saves SET world_level=$2,world_change_after=clock_timestamp()+interval '24 hours',
		world_level_revision=world_level_revision+1
		WHERE account_id=$1 RETURNING world_level,world_change_after`, account, desired).Scan(&progress.WorldLevel, &progress.WorldChangeAfter)
	return progress, err
}
