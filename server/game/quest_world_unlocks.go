package game

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (start PlayerStart) validateQuestWorldUnlocks(layouts map[string]*exploration.Layout) error {
	for _, quest := range start.quests {
		if quest.Requirements != nil {
			for _, region := range quest.Requirements.Regions {
				if start.worldPolicies[region.World].Lifetime != WorldPermanent {
					return fmt.Errorf("quest %q requires undefined permanent region %q", quest.Key, region.World)
				}
				if region.Gate != "" {
					layout := layouts[region.Map]
					if layout == nil || !start.worldPolicies[region.World].RecordChanges ||
						layout.Key != region.World && layout.Parent != region.World {
						return fmt.Errorf("quest %q requires a region gate outside world %q", quest.Key, region.World)
					}
					if gate, found := layout.WorldObject(region.Gate); !found || !gate.OpensPassage() {
						return fmt.Errorf("quest %q requires unknown region gate %q", quest.Key, region.Gate)
					}
				}
			}
		}
		for _, key := range quest.UnlockWorlds {
			if start.homes[key] {
				return fmt.Errorf("quest %q cannot unlock Home %q as a main world", quest.Key, key)
			}
			if start.worldPolicies[key].Lifetime != WorldPermanent {
				return fmt.Errorf("quest %q unlocks an undefined permanent world %q", quest.Key, key)
			}
		}
		for _, unlock := range quest.UnlockGates {
			policy := start.worldPolicies[unlock.World]
			layout := layouts[unlock.Map]
			if !policy.RecordChanges || policy.Lifetime != WorldPermanent || layout == nil ||
				layout.Key != unlock.World && layout.Parent != unlock.World {
				return fmt.Errorf("quest %q unlocks a gate outside its permanent world", quest.Key)
			}
			gate, exists := layout.WorldObject(unlock.Gate)
			if !exists || !gate.QuestOnly || !gate.OpensPassage() {
				return fmt.Errorf("quest %q requires a quest-controlled gate %q on map %q", quest.Key, unlock.Gate, unlock.Map)
			}
		}
	}
	return nil
}

// finishQuestWorldUnlocks runs inside the quest completion transaction. Older
// checkpoints see the committed world revision through the existing projection.
func (s *Service) finishQuestWorldUnlocks(ctx context.Context, tx *sql.Tx, account string, quest quests.Definition) error {
	for _, mode := range quest.UnlockWorlds {
		if _, err := scene.UnlockMainWorldTx(ctx, tx, account, mode, scene.MapStart(s.layouts[mode])); err != nil {
			return err
		}
	}
	if len(quest.UnlockWorlds) != 0 {
		unlocked, err := s.checkMultiplayerUnlock(ctx, tx, account)
		if err != nil {
			return err
		}
		if unlocked {
			if err := worlds.UnlockOwnerVisitsTx(ctx, tx, account); err != nil {
				return err
			}
		}
	}
	gates := slices.Clone(quest.UnlockGates)
	slices.SortStableFunc(gates, func(a, b quests.GateUnlock) int {
		return cmp.Compare(a.World, b.World)
	})
	for _, unlock := range gates {
		saved, err := worlds.LockOwnedTx(ctx, tx, account, unlock.World, true)
		if err != nil {
			return worlds.StateError(err)
		}
		_, changed, err := exploration.RecordMechanismTx(ctx, tx, saved, unlock.Map, unlock.Gate)
		if err != nil {
			return err
		}
		if changed {
			if _, err := worlds.SaveTx(ctx, tx, saved, saved.Data); err != nil {
				return worlds.StateError(err)
			}
		}
	}
	return nil
}
