package exploration

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
)

func (m *Layout) ResolveSkillEffects(effects []combat.CharacterEffect) error {
	m.ResolvedSkillEffects = nil
	if len(m.SkillEffects) == 0 {
		return nil
	}
	m.ResolvedSkillEffects = make(map[uint32]combat.CharacterEffect, len(m.SkillEffects))
	projectiles := m.ProjectileSkills()
	for action, key := range m.SkillEffects {
		_, supported := projectiles[action]
		if m.Spatial != nil {
			supported = supported || slices.ContainsFunc(m.Spatial.Attacks, func(attack spatial.Attack) bool { return attack.Kind == action })
		} else {
			supported = supported || action == combat.MeleeAction || action == combat.AttackBuffAction
		}
		index := slices.IndexFunc(effects, func(effect combat.CharacterEffect) bool { return effect.Key == key })
		if !supported || m.Home || index < 0 || effects[index].Revive {
			return fmt.Errorf("map %q action %d has an invalid self effect %q", m.Key, action, key)
		}
		m.ResolvedSkillEffects[action] = effects[index]
	}
	return nil
}
