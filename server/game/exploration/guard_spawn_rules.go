package exploration

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// GuardSpawnRule applies to one named guard. A zero explicit respawn time
// makes its defeat permanent. Omission uses the default for that guard kind.
type GuardSpawnRule struct {
	RespawnSeconds      *uint32 `json:"respawn_seconds,omitempty"`
	InitialDelaySeconds uint32  `json:"initial_delay_seconds,omitempty"`
	RequiresChest       string  `json:"requires_chest,omitempty"`
	RequiresMechanism   string  `json:"requires_mechanism,omitempty"`
}

func (r GuardSpawnRule) NeedsActivation() bool {
	return r.InitialDelaySeconds != 0 || r.RequiresChest != "" || r.RequiresMechanism != ""
}

func (m Layout) GuardSpawnKey(ordinal uint32) string {
	if ordinal == 0 || ordinal > uint32(m.DungeonGuardCount()) {
		return ""
	}
	return m.guardSpawn(combat.FirstGuardActor + netcode.ActorID(ordinal-1))
}

func (m Layout) GuardSpawnRule(ordinal uint32) GuardSpawnRule {
	return m.GuardSpawns[m.GuardSpawnKey(ordinal)]
}

func (m Layout) GuardRespawn(ordinal uint32) (seconds uint32, permanent bool) {
	actor := combat.FirstGuardActor + netcode.ActorID(ordinal-1)
	if m.isCriticalGuard(actor) || m.IsWorldBoss(actor) {
		return 0, false
	}
	if rule := m.GuardSpawnRule(ordinal); rule.RespawnSeconds != nil {
		return *rule.RespawnSeconds, *rule.RespawnSeconds == 0
	}
	return m.OrdinaryGuardRespawnSeconds, false
}

func (m Layout) IsBossSpawn(ordinal uint32) bool {
	return ordinal != 0 && m.IsWorldBoss(combat.FirstGuardActor+netcode.ActorID(ordinal-1))
}

const automaticBossSpawnPrefix = "boss-ordinal."

func (m Layout) GuardRefreshKey(ordinal uint32) string {
	if key := m.GuardSpawnKey(ordinal); key != "" {
		return key
	}
	if m.IsBossSpawn(ordinal) {
		return automaticBossSpawnPrefix + strconv.FormatUint(uint64(ordinal), 10)
	}
	return ""
}

func (m Layout) HasGuardActivations() bool {
	for _, rule := range m.GuardSpawns {
		if rule.NeedsActivation() {
			return true
		}
	}
	return false
}

func (m Layout) TracksGuardDefeats() bool {
	return m.OrdinaryGuardRespawnSeconds != 0 || len(m.GuardSpawns) != 0 || len(m.BossRewards) != 0 ||
		slices.ContainsFunc(m.CollectionNodes, func(node CollectionNode) bool { return node.RequiresGuard != "" })
}

func (m Layout) validateGuardSpawnRules() error {
	if m.Dungeon != nil && (len(m.GuardSpawns) != 0 || m.TracksGuardDefeats()) {
		return fmt.Errorf("dungeon map %q cannot configure persistent guard spawn rules", m.Key)
	}
	chests := make(map[string]CollectionNode, len(m.CollectionNodes))
	for _, node := range m.CollectionNodes {
		if node.Kind == CollectionChest {
			chests[node.Key] = node
		}
		if node.RequiresGuard != "" && (node.Kind != CollectionChest || !m.HasGuardRewardSource(node.RequiresGuard)) {
			return fmt.Errorf("collection node %q in %q requires an unknown or invalid guard %q", node.Key, m.Key, node.RequiresGuard)
		}
	}
	for key, rule := range m.GuardSpawns {
		if !m.HasGuardRewardSource(key) || rule.InitialDelaySeconds > MaxGuardRefreshSeconds ||
			rule.RespawnSeconds != nil && *rule.RespawnSeconds > MaxGuardRefreshSeconds {
			return fmt.Errorf("invalid guard spawn rule %q in %q", key, m.Key)
		}
		if rule.RequiresChest != "" {
			if _, exists := chests[rule.RequiresChest]; !exists {
				return fmt.Errorf("guard %q in %q requires an unknown chest %q", key, m.Key, rule.RequiresChest)
			}
			seen := map[string]bool{key: true}
			for next := chests[rule.RequiresChest].RequiresGuard; next != ""; next = chests[m.GuardSpawns[next].RequiresChest].RequiresGuard {
				if seen[next] {
					return fmt.Errorf("guard %q in %q has a circular chest requirement", key, m.Key)
				}
				seen[next] = true
			}
		}
		if rule.RequiresMechanism != "" && !slices.ContainsFunc(m.WorldObjects, func(object WorldObject) bool {
			return object.Key == rule.RequiresMechanism
		}) {
			return fmt.Errorf("guard %q in %q requires an unknown mechanism %q", key, m.Key, rule.RequiresMechanism)
		}
	}
	for ordinal := 1; ordinal <= m.DungeonGuardCount(); ordinal++ {
		if strings.HasPrefix(m.GuardSpawnKey(uint32(ordinal)), automaticBossSpawnPrefix) {
			return fmt.Errorf("guard spawn prefix %q is reserved for unnamed Boss records", automaticBossSpawnPrefix)
		}
		if m.IsBossSpawn(uint32(ordinal)) && m.GuardSpawnRule(uint32(ordinal)).RespawnSeconds != nil {
			return fmt.Errorf("boss %d in %q uses the reward station's respawn rule", ordinal, m.Key)
		}
	}
	return nil
}
