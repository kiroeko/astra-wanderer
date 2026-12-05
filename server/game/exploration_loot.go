package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/home"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

const (
	lootLifetime = exploration.LootLifetime
)

type ExplorationStatus struct {
	Progress              exploration.ExplorationProgress  `json:"progress"`
	Drops                 []exploration.Loot               `json:"drops"`
	Nodes                 []exploration.CollectionNodeView `json:"nodes"`
	Home                  *home.Decorations                `json:"home,omitempty"`
	Dungeon               *dungeons.CompletionView         `json:"dungeon,omitempty"`
	DungeonRun            *combat.DungeonProgress          `json:"dungeon_run,omitempty"`
	BossRewards           []exploration.BossRewardStation  `json:"boss_rewards,omitempty"`
	UnlockedRevivalPoints []string                         `json:"unlocked_revival_points,omitempty"`
}

func readProgress(character characters.Profile) (exploration.ExplorationProgress, error) {
	saved, err := roles.Read(character)
	if err != nil {
		return exploration.ExplorationProgress{}, postgres.ErrInvalid
	}
	return exploration.ExplorationProgress{Level: saved.CurrentLevel(), Experience: saved.Experience}, nil
}

// Saved-world loot belongs to its world and map. A room identifies transient
// loot and provides authority for the requester, even when the map reopened.
type lootLocation struct {
	room, mapKey, worldID string
	epoch                 uint64
	member                RoomObservation
	seat                  ExplorationSeat
}

func (s *Service) pickUp(ctx context.Context, place lootLocation, dropID string) (exploration.PickupReceipt, error) {
	if place.seat == nil {
		return exploration.PickupReceipt{}, identity.ErrForbidden
	}
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (exploration.PickupReceipt, error) {
		profile, err := place.seat.LockCharacter(ctx, tx)
		if err != nil {
			return exploration.PickupReceipt{}, err
		}
		return claimLoot(ctx, tx, place, profile, dropID)
	})
}

func awardExplorationItem(ctx context.Context, tx *sql.Tx, character, source, receipt string, item assets.ItemStack) error {
	writer, err := assets.LockCharacterTx(ctx, tx, character)
	if err != nil {
		return err
	}
	return writer.CreditReward(ctx, assets.GoldCurrency, source, receipt, nil, item)
}

func (place lootLocation) dropScope() exploration.LootScope {
	return exploration.LootScope{Room: place.room, Map: place.mapKey, World: place.worldID, Epoch: place.epoch}
}

func claimLoot(ctx context.Context, tx *sql.Tx, place lootLocation, profile characters.Profile, dropID string) (exploration.PickupReceipt, error) {
	return exploration.ClaimDropTx(ctx, tx, place.dropScope(), profile.ID, dropID, func() (exploration.ExplorationProgress, error) {
		return readProgress(profile)
	})
}

func (s *Service) PruneExpiredLoot(ctx context.Context) error {
	if err := exploration.PruneDrops(ctx, s.Store.DB()); err != nil {
		return err
	}
	return exploration.PruneBossRewards(ctx, s.Store.DB())
}

func (s *Service) nearbyLoot(ctx context.Context, place lootLocation, character characters.Profile, actor netcode.ActorState, grid netcode.RecordGrid) (ExplorationStatus, error) {
	progress, err := readProgress(character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	drops, err := exploration.VisibleDrops(ctx, s.Store.DB(), place.dropScope(), character.ID, s.layouts[place.mapKey], actor, grid)
	if err != nil {
		return ExplorationStatus{}, err
	}
	return ExplorationStatus{Progress: progress, Drops: drops, Nodes: []exploration.CollectionNodeView{}}, nil
}
