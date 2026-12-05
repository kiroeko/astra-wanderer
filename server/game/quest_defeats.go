package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
)

func (s *Service) recordDefeatProgress(ctx context.Context, tx *sql.Tx, rewards exploration.GuardRewards) error {
	if err := s.quests.RecordDefeatsTx(ctx, tx, rewards); err != nil {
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
