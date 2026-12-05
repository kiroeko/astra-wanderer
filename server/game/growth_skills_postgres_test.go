package game

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestPostgresCharacterSkillsSpendConfirmedMaterialsAndAffectOnlyTheirAction(t *testing.T) {
	store := testStore(t)
	s, owner, _ := progressionFixture(t, store)
	ctx := t.Context()
	const shot = exploration.OrdinaryArrowAction
	request := growthRequest{Character: owner.ID, Operation: "skill", Skill: "skill"}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "too-soon", request); !errors.Is(err, errSkillCharacterLevel) {
		t.Fatalf("underleveled character could upgrade skill: %v", err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (characters.Profile, error) {
		return roles.WriteLevelsTx(ctx, tx, owner, leveling.Progress{Level: 5})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "ranged", request); !errors.Is(err, errGrowthMaterial) {
		t.Fatalf("skill was upgraded without confirmed costs: %v", err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "skill-manual", assets.WalletAmounts{assets.GoldCurrency: 11},
		assets.ItemStack{Key: "skill-manual", Quantity: 3}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, err := s.mutateGrowth(ctx, owner.AccountID, "ranged", request)
		var grown growthView
		if err != nil || json.Unmarshal(result, &grown) != nil || grown.Level != 5 || len(grown.Skills) != 3 ||
			grown.Skills[0].Level != 1 || grown.Skills[1].Level != 2 || grown.Skills[2].Level != 1 || grown.Skills[1].DamageBonus != 2 {
			t.Fatalf("skill upgrade was not independent and replayable: %s (%v)", result, err)
		}
	}
	request.Skill = "normal-attack"
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "ranged", request); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("different skill reused the idempotency key: %v", err)
	}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "normal", request); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "normal-next", request); !errors.Is(err, errSkillCharacterLevel) {
		t.Fatalf("the next skill level should require character level 10: %v", err)
	}
	items, err := assets.ReadItems(ctx, store.DB(), owner.ID)
	if err != nil || len(items) != 1 || items[0].Key != "skill-manual" || items[0].Quantity != 1 {
		t.Fatalf("only two skill materials should have been spent: %+v (%v)", items, err)
	}
	wallet, err := assets.ReadWallet(ctx, store.DB(), owner.ID)
	if err != nil || wallet[assets.GoldCurrency] != 1 {
		t.Fatalf("wrong skill gold charge: %+v (%v)", wallet, err)
	}
	withConstellation, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (characters.Profile, error) {
		saved, err := characters.LockOwned(ctx, tx, owner.AccountID, owner.ID)
		if err != nil {
			return characters.Profile{}, err
		}
		growth, err := roles.Read(saved)
		if err != nil {
			return characters.Profile{}, err
		}
		growth.Growth.Refinement, growth.Growth.DuplicateAcquisitions = 6, 6
		return roles.WriteGrowthTx(ctx, tx, saved, growth.Growth)
	})
	if err != nil {
		t.Fatal(err)
	}
	admission, err := PersonalPositionAdmission(s.templates, s.growth)(withConstellation, nil)
	var profile combat.PlayerProfile
	if err != nil || json.Unmarshal(admission, &profile) != nil || profile.Attributes.Damage == nil || *profile.Attributes.Damage != 14 ||
		profile.MeleeDamageBonus != 7 || profile.ProjectileDamageBonus[shot] != 14 || profile.ProjectileDamageBonus[exploration.BurstAction] != 18 {
		t.Fatalf("constellations did not boost every action independently: %s (%v)", admission, err)
	}
}
