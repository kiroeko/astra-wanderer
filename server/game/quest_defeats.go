package game

import (
	"context"
	"database/sql"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
)

func validGuardSpawnFilter(layout *exploration.Layout, sources []string) bool {
	names := layout.DungeonGuardKeys()
	seen := make(map[string]bool, len(sources))
	for _, source := range sources {
		if source == "" || seen[source] || !slices.Contains(names, source) {
			return false
		}
		seen[source] = true
	}
	return true
}

func (catalog questCatalog) hasDefeatObjective(mode string) bool {
	for _, quest := range catalog {
		for _, step := range quest.Steps {
			if step.Mode == mode && step.Defeats > 0 {
				return true
			}
		}
	}
	return false
}

// recordDefeats uses contributors captured by the authority at the defeat tick.
// A replayed delivery, including several characters of one account,
// can credit a particular defeat to a particular objective only once.
func (catalog questCatalog) recordDefeats(ctx context.Context, tx *sql.Tx, rewards exploration.GuardRewards) error {
	if len(rewards.Defeats) == 0 || !catalog.hasDefeatObjective(rewards.MapKey) {
		return nil
	}
	for _, defeat := range rewards.Defeats {
		if len(defeat.Contributors) == 0 {
			continue
		}
		eventKey := rewards.DefeatKey(defeat.Guard)
		for _, quest := range catalog {
			for _, step := range quest.Steps {
				if step.Mode != rewards.MapKey || step.Defeats == 0 ||
					len(step.GuardSpawns) != 0 && !slices.Contains(step.GuardSpawns, defeat.Spawn) ||
					len(step.StageGuards) != 0 && !slices.Contains(step.StageGuards, defeat.Spawn) {
					continue
				}
				_, err := tx.ExecContext(ctx, `WITH eligible AS (
					SELECT q.account_id,q.quest_key,q.step_key FROM player_quests q JOIN accounts a ON a.id=q.account_id
					WHERE q.quest_key=$2 AND q.step_key=$3 AND q.entered AND q.step_since <= $4
					AND q.objective_count < $5 AND a.deletion_requested_at IS NULL
					AND (NOT $8::boolean OR COALESCE(q.world_id,'')=$9)
					AND (NOT $7::boolean OR $8::boolean OR EXISTS (SELECT 1 FROM player_main_quest_runs m
						WHERE m.account_id=q.account_id AND m.quest_key=q.quest_key AND m.world_id=$9
						AND m.started_at<=$4 AND m.ended_at IS NULL))
					AND ($7::boolean OR NOT EXISTS (SELECT 1 FROM player_main_quest_runs m
						WHERE m.account_id=q.account_id AND m.started_at <= $4 AND (m.ended_at IS NULL OR $4 < m.ended_at)))
					AND EXISTS (SELECT 1 FROM characters c WHERE c.account_id=q.account_id AND c.id=ANY($1::varchar[]))
					ORDER BY q.account_id FOR UPDATE OF q
				), recorded AS (
					INSERT INTO player_quest_defeats (account_id,quest_key,step_key,event_key)
					SELECT account_id,quest_key,step_key,$6 FROM eligible ON CONFLICT DO NOTHING
					RETURNING account_id,quest_key,step_key
				) UPDATE player_quests q SET objective_count=q.objective_count+1 FROM recorded r
					WHERE q.account_id=r.account_id AND q.quest_key=r.quest_key AND q.step_key=r.step_key`,
					defeat.Contributors, quest.Key, step.Key, rewards.OccurredAt, step.Defeats, eventKey, quest.Kind == "main",
					quest.RoomVariant == step.Mode, rewards.WorldID)
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Service) recordDefeatProgress(ctx context.Context, tx *sql.Tx, rewards exploration.GuardRewards) error {
	if err := s.quests.recordDefeats(ctx, tx, rewards); err != nil {
		return err
	}
	for _, defeat := range rewards.Defeats {
		if len(defeat.Contributors) == 0 {
			continue
		}
		if err := s.objectives.RecordTx(ctx, tx, objectives.Event{Kind: objectives.GuardDefeat, Map: rewards.MapKey, Source: defeat.Spawn,
			Key: rewards.DefeatKey(defeat.Guard), At: rewards.OccurredAt, Characters: defeat.Contributors}); err != nil {
			return err
		}
		if err := s.awardDefeatAffinity(ctx, tx, rewards, defeat); err != nil {
			return err
		}
	}
	return nil
}
