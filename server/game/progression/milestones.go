package progression

import (
	"context"
	"database/sql"
	"time"
)

type LevelMilestone struct {
	Level     int       `json:"level"`
	ReachedAt time.Time `json:"reached_at"`
}

func (rules Rules) ValidLevelMilestones(saved WorldProgress, milestones []LevelMilestone) bool {
	level, at := 1, time.Time{}
	for _, milestone := range milestones {
		if milestone.Level <= level || milestone.Level > MaxPlayerLevel || milestone.ReachedAt.IsZero() || milestone.ReachedAt.Before(at) {
			return false
		}
		level, at = milestone.Level, milestone.ReachedAt
	}
	return level == rules.PlayerLevel(saved.PlayerExperience, saved.UnlockedWorldLevel)
}

func ReadLevelMilestones(ctx context.Context, tx *sql.Tx, account string) ([]LevelMilestone, error) {
	rows, err := tx.QueryContext(ctx, `SELECT level,reached_at FROM player_level_milestones WHERE account_id=$1 ORDER BY level`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var milestones []LevelMilestone
	for rows.Next() {
		var milestone LevelMilestone
		if err := rows.Scan(&milestone.Level, &milestone.ReachedAt); err != nil {
			return nil, err
		}
		milestone.ReachedAt = milestone.ReachedAt.UTC()
		milestones = append(milestones, milestone)
	}
	return milestones, rows.Err()
}

func restoreLevelMilestones(ctx context.Context, tx *sql.Tx, account string, milestones []LevelMilestone) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_level_milestones WHERE account_id=$1`, account); err != nil {
		return err
	}
	for _, milestone := range milestones {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_level_milestones (account_id,level,reached_at) VALUES ($1,$2,$3)`,
			account, milestone.Level, milestone.ReachedAt); err != nil {
			return err
		}
	}
	return nil
}
