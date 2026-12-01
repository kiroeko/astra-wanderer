package game

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresCharacterSkillsSpendConfirmedMaterialsAndAffectOnlyTheirAction(t *testing.T) {
	store := testStore(t)
	s, owner, _ := progressionFixture(t, store)
	ctx := t.Context()
	const material = "forest-supply"
	const shot = exploration.OrdinaryArrowAction
	specs := s.templates.Definitions()
	specs[0].SkillGrowth = []SkillGrowthSpec{
		{Key: "slash", Name: "Slash", Action: combat.MeleeAction, MaxLevel: 2, DamagePerLevel: 4, Cost: assets.ItemStack{Key: material, Quantity: 1}},
		{Key: "shot", Name: "Shot", Action: shot, MaxLevel: 10, DamagePerLevel: 7, Cost: assets.ItemStack{Key: material, Quantity: 1}},
	}
	var err error
	s.templates, err = NewTemplateCatalog(specs)
	if err != nil {
		t.Fatal(err)
	}
	request := growthRequest{Character: owner.ID, Operation: "skill", Skill: "shot"}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "shot-upgrade", request); !errors.Is(err, errGrowthMaterial) {
		t.Fatalf("a skill was upgraded without confirmed materials: %v", err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "skill-books", nil, assets.ItemStack{Key: material, Quantity: 3}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, err := s.mutateGrowth(ctx, owner.AccountID, "shot-upgrade", request)
		var upgraded growthView
		if err != nil || json.Unmarshal(result, &upgraded) != nil || upgraded.Level != 1 || upgraded.Experience != 0 ||
			len(upgraded.Skills) != 2 || upgraded.Skills[0].Level != 1 || upgraded.Skills[1].Level != 2 ||
			upgraded.Skills[1].DamageBonus != 7 || upgraded.Stats.AttackDamage != 10 {
			t.Fatalf("ranged upgrade affected the wrong progression or returned the wrong receipt: %s (%v)", result, err)
		}
	}
	request.Skill = "slash"
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "shot-upgrade", request); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("a different skill reused the same receipt: %v", err)
	}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "slash-upgrade", request); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "slash-at-max", request); !errors.Is(err, errSkillLevel) {
		t.Fatalf("a skill exceeded its configured maximum: %v", err)
	}
	items, err := assets.ReadItems(ctx, store.DB(), owner.ID)
	if err != nil || len(items) != 1 || items[0].Key != material || items[0].Quantity != 1 {
		t.Fatalf("only two skill materials should have been spent: %+v (%v)", items, err)
	}
	saved, err := store.Character(ctx, owner.AccountID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	admission, err := PersonalPositionAdmission(s.templates, s.growth)(saved.Profile, nil)
	var profile combat.PlayerProfile
	if err != nil || json.Unmarshal(admission, &profile) != nil || profile.Attributes.Damage == nil || *profile.Attributes.Damage != 14 ||
		profile.RangedDamageBonus != 0 || len(profile.ProjectileDamageBonus) != 1 || profile.ProjectileDamageBonus[shot] != 7 {
		t.Fatalf("admission merged independent skill bonuses incorrectly: %s (%v)", admission, err)
	}
}
