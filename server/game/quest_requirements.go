package game

import (
	"context"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
)

func (s *Service) requireQuestUnlock(ctx context.Context, db quests.RowReader, account string, quest quests.Definition) error {
	affinity, err := s.questAffinityMet(ctx, db, account, quest.Key)
	if err != nil {
		return err
	}
	if !affinity {
		return quests.ErrLocked
	}
	if quest.Requirements == nil {
		return nil
	}
	level, err := s.progression.ReadLevel(ctx, db, account)
	if err != nil {
		return err
	}
	met, err := quest.Requirements.Met(ctx, db, account, level)
	if err == nil && !met {
		return quests.ErrLocked
	}
	return err
}
