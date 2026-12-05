package combat

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestStoredBuffLayersFitAFullAdmission(t *testing.T) {
	rules := make([]TimedBuff, MaxTimedBuffLayers)
	for i := range rules {
		key := fmt.Sprintf("%s%02d", strings.Repeat("b", 62), i)
		rules[i] = TimedBuff{Character: strings.Repeat("c", 64), Key: key, Layer: math.MaxInt64 - MaxTimedBuffLayers + uint64(i),
			ExpiresAt: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), Rule: TimedBuffRule{
				Key: key, DurationSeconds: 86400, ExclusiveGroup: strings.Repeat("g", 64), Priority: math.MinInt32,
				MaxStacks: MaxTimedBuffLayers, CombatModifiers: CombatModifiers{Attack: 1_000_000, Defense: 1_000_000},
			}}
	}
	damage := int32(1_000_000)
	profile := PlayerProfile{
		Campaign: true, Health: &damage, MeleeDamageBonus: damage, RangedDamageBonus: damage,
		Attributes: FighterAttributes{MaxHealth: &damage, Damage: &damage, Range: &damage},
		TimedBuffs: StoredBuffLayers(rules), ProjectileDamageBonus: make(map[uint32]int32),
		Passage: &PassageCombat{Health: damage, TickRate: 240, MeleeWait: 144_000,
			ProjectileWait: make(map[uint32]uint32), ActionWait: make(map[uint32]uint32)},
	}
	for i := range uint32(MaxProjectileActions) {
		action := math.MaxUint32 - MaxProjectileActions + 1 + i
		profile.ProjectileActions = append(profile.ProjectileActions, action)
		profile.ProjectileDamageBonus[action] = damage
		profile.Passage.ProjectileWait[action] = 144_000
	}
	for i := range uint32(MaxSpatialMeleeActions + MaxProjectileActions) {
		profile.Passage.ActionWait[math.MaxUint32-i] = 158_400
	}
	formation := &FormationAdmission{ID: strings.Repeat("f", 64), Revision: math.MaxInt64}
	for i := range FormationSize {
		id := fmt.Sprintf("%s%d", strings.Repeat("c", 63), i)
		formation.Members = append(formation.Members, FormationMember{ID: id, Template: strings.Repeat("t", 64), Profile: profile})
	}
	formation.Active = formation.Members[0].ID
	entry := PlayerProfile{Formation: formation, Campaign: true, CampaignPrincipal: formation.Active, Passage: profile.Passage}
	if err := entry.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > netcode.MaxSeatDataBytes {
		t.Fatalf("formation with stored buffs requires %d bytes, admission limit is %d", len(raw), netcode.MaxSeatDataBytes)
	}
	edit, err := json.Marshal(FormationEdit{Phase: FormationApply, Seat: 1, Token: strings.Repeat("r", 64), Formation: *formation})
	if err != nil {
		t.Fatal(err)
	}
	if len(edit) > netcode.MaxRoomSignalBytes {
		t.Fatalf("formation update with stored buffs requires %d bytes, signal limit is %d", len(edit), netcode.MaxRoomSignalBytes)
	}
}
