package exploration

import (
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const (
	DropProbabilityScale = 10_000
	MaxWorldLevel        = 8
)

type LootEntry struct {
	Item        string `json:"item"`
	Probability int    `json:"probability"`
	MinQuantity int64  `json:"min_quantity"`
	MaxQuantity int64  `json:"max_quantity"`
	Direct      bool   `json:"direct,omitempty"`
}

type WorldLootTable map[uint32][]LootEntry

type GuardLootRule struct {
	Guard int            `json:"guard"`
	Ranks WorldLootTable `json:"ranks"`
}

func (table WorldLootTable) valid() bool {
	if len(table) != MaxWorldLevel {
		return false
	}
	for level := uint32(1); level <= MaxWorldLevel; level++ {
		items, exists := table[level]
		if !exists {
			return false
		}
		seen := make(map[string]bool, len(items))
		for _, entry := range items {
			if !validKey(entry.Item) || seen[entry.Item] || entry.Probability < 0 || entry.Probability > DropProbabilityScale ||
				entry.MinQuantity < 1 || entry.MaxQuantity < entry.MinQuantity || entry.MaxQuantity > 10_000 {
				return false
			}
			seen[entry.Item] = true
		}
	}
	return true
}

type BossRewardRule struct {
	Guard       int             `json:"guard"`
	Radius      int32           `json:"radius"`
	StaminaCost int64           `json:"stamina_cost,omitempty"`
	Cost        *BossRewardCost `json:"cost,omitempty"`
	Items       []Drop          `json:"items"`
}

type BossRewardCost struct {
	Item       assets.ItemStack     `json:"item,omitzero"`
	Currencies assets.WalletAmounts `json:"currencies,omitempty"`
}

func (rule BossRewardRule) Valid() bool {
	if rule.Guard < 1 || rule.Radius < 1 || rule.Radius > 5_000 || rule.StaminaCost < 0 || len(rule.Items) == 0 {
		return false
	}
	if rule.Cost != nil && !assets.ValidBundle(rule.Cost.Currencies, rule.Cost.Item) {
		return false
	}
	for i, item := range rule.Items {
		if !validGuardDrop(&item) || slices.ContainsFunc(rule.Items[:i], func(other Drop) bool { return other.Item == item.Item }) {
			return false
		}
	}
	return true
}

func (m Layout) validateWorldLoot() error {
	if m.WorldLoot != nil && (m.Drop != nil || !m.WorldLoot.valid()) {
		return fmt.Errorf("invalid ranked world loot in %q", m.Key)
	}
	if (m.WorldLoot != nil || len(m.GuardLoot) != 0) && m.DropAudience == DropForFinisher {
		return fmt.Errorf("ranked world loot in %q requires the room audience", m.Key)
	}
	guardCount := len(m.Guards)
	if m.Spatial != nil {
		guardCount = m.Spatial.Simulation.GuardCount()
	}
	authored := make(map[int]bool)
	for _, encounter := range m.CriticalEncounters {
		authored[encounter.Guard] = true
	}
	for _, entry := range m.GuardLoot {
		if entry.Guard < 1 || entry.Guard > guardCount || authored[entry.Guard] || !entry.Ranks.valid() {
			return fmt.Errorf("invalid guard loot entry %d in %q", entry.Guard, m.Key)
		}
		authored[entry.Guard] = true
	}
	for _, rule := range m.BossRewards {
		if rule.Guard > guardCount || authored[rule.Guard] || !rule.Valid() {
			return fmt.Errorf("invalid boss reward entry %d in %q", rule.Guard, m.Key)
		}
		authored[rule.Guard] = true
	}
	return nil
}

type rolledGuardLoot struct {
	Drop
	Direct bool
}

func (m Layout) guardOrdinal(actor netcode.ActorID) int {
	first := combat.FirstGuardActor
	if actor < first {
		return 0
	}
	return int(actor-first) + 1
}

func (m Layout) bossReward(actor netcode.ActorID) (BossRewardRule, bool) {
	ordinal := m.guardOrdinal(actor)
	index := slices.IndexFunc(m.BossRewards, func(rule BossRewardRule) bool { return rule.Guard == ordinal })
	if index < 0 {
		return BossRewardRule{}, false
	}
	return m.BossRewards[index], true
}

func (m Layout) IsWorldBoss(actor netcode.ActorID) bool {
	_, found := m.bossReward(actor)
	return found
}

func (m Layout) guardLoot(actor netcode.ActorID) WorldLootTable {
	ordinal := m.guardOrdinal(actor)
	for _, entry := range m.GuardLoot {
		if entry.Guard == ordinal {
			return entry.Ranks
		}
	}
	return m.WorldLoot
}

func (m Layout) rollGuardLoot(guard netcode.ActorID, level uint32, defeatKey string) []rolledGuardLoot {
	table := m.guardLoot(guard)
	if table == nil {
		if m.Drop == nil {
			return nil
		}
		return []rolledGuardLoot{{Drop: m.GuardRewardAtLevel(*m.Drop, level)}}
	}
	random := rand.New(rand.NewChaCha8(sha256.Sum256([]byte(defeatKey))))
	var result []rolledGuardLoot
	for _, entry := range table[level] {
		if random.IntN(DropProbabilityScale) >= entry.Probability {
			continue
		}
		quantity := entry.MinQuantity + random.Int64N(entry.MaxQuantity-entry.MinQuantity+1)
		result = append(result, rolledGuardLoot{Drop: Drop{Item: entry.Item, Quantity: quantity}, Direct: entry.Direct})
	}
	return result
}

func (m Layout) HasWorldLoot() bool {
	return m.Drop != nil || len(m.WorldLoot) != 0 || len(m.GuardLoot) != 0 || len(m.BossRewards) != 0
}

func (m Layout) HasGroundLoot() bool {
	return m.Drop != nil || m.hasGuardLootDelivery(false)
}

func (m Layout) NeedsRewardSettlement() bool {
	return len(m.BossRewards) != 0 || m.hasGuardLootDelivery(true)
}

func (m Layout) hasGuardLootDelivery(direct bool) bool {
	for _, table := range append([]GuardLootRule{{Ranks: m.WorldLoot}}, m.GuardLoot...) {
		for _, entries := range table.Ranks {
			if slices.ContainsFunc(entries, func(entry LootEntry) bool { return entry.Direct == direct }) {
				return true
			}
		}
	}
	return false
}

func (m Layout) WithoutWorldLoot() Layout {
	m.Drop, m.WorldLoot, m.GuardLoot, m.BossRewards = nil, nil, nil, nil
	m.DropAudience = ""
	return m
}
