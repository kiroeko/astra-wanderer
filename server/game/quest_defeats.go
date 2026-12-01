package game

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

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

// recordDefeats uses the same authority-approved participants as exploration
// rewards. A replayed delivery, including several characters of one account,
// can credit a particular defeat to a particular objective only once.
func (catalog questCatalog) recordDefeats(ctx context.Context, tx *sql.Tx, rewards exploration.GuardRewards) error {
	if len(rewards.Drops) == 0 || !catalog.hasDefeatObjective(rewards.MapKey) {
		return nil
	}
	contributors := make(map[netcode.ActorID][]string)
	for _, drop := range rewards.Drops {
		contributors[drop.Guard] = append(contributors[drop.Guard], drop.Character)
	}
	for _, guard := range slices.Sorted(maps.Keys(contributors)) {
		eventKey := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s/%d/%d/%d", rewards.Room, rewards.Epoch, rewards.Tick, guard)))
		for _, quest := range catalog {
			for _, step := range quest.Steps {
				if step.Mode != rewards.MapKey || step.Defeats == 0 {
					continue
				}
				_, err := tx.ExecContext(ctx, `WITH eligible AS (
					SELECT q.account_id,q.quest_key,q.step_key FROM player_quests q JOIN accounts a ON a.id=q.account_id
					WHERE q.quest_key=$2 AND q.step_key=$3 AND q.entered AND q.step_since <= $4
					AND q.objective_count < $5 AND a.deletion_requested_at IS NULL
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
					contributors[guard], quest.Key, step.Key, rewards.OccurredAt, step.Defeats, eventKey, quest.Kind == "main")
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}
