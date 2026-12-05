package game

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/equipment"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestGrowthChangeUsesLargestRepresentableValue(t *testing.T) {
	materials := []leveling.Material{{Key: "three", Experience: 3}, {Key: "five", Experience: 5}}
	for limit := int64(0); limit < 50; limit++ {
		var want int64
		for a := int64(0); a*3 <= limit; a++ {
			for b := int64(0); a*3+b*5 <= limit; b++ {
				want = max(want, a*3+b*5)
			}
		}
		change := leveling.MakeChange(materials, limit)
		got, err := leveling.ExperienceFrom(materials, change)
		if got != want || err != nil {
			t.Fatalf("change for %d returned %d, want %d (%+v, %v)", limit, got, want, change, err)
		}
	}
}

func TestPostgresCharacterReachesEightyThroughSevenBreakthroughs(t *testing.T) {
	store := testStore(t)
	s, owner, _ := progressionFixture(t, store)
	ctx := t.Context()
	lockHealth := func(health int32) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, combat.WriteHealthTx(ctx, tx, owner.AccountID, owner.ID, health)
		}); err != nil {
			t.Fatal(err)
		}
	}
	mutate := func(key, operation string, materials ...assets.ItemStack) (growthView, error) {
		result, err := s.mutateGrowth(ctx, owner.AccountID, key, growthRequest{Character: owner.ID, Operation: operation, Materials: materials})
		var view growthView
		if err == nil {
			err = json.Unmarshal(result, &view)
		}
		return view, err
	}
	book := func(quantity int64) assets.ItemStack {
		return assets.ItemStack{Key: "character-exp-large", Quantity: quantity}
	}
	lockHealth(0)
	if _, err := mutate("defeated", "experience", book(1)); !errors.Is(err, errGrowthDefeated) {
		t.Fatalf("defeated character accepted experience: %v", err)
	}
	lockHealth(40)
	if _, err := mutate("insufficient-xp", "experience", assets.ItemStack{Key: "character-exp-small", Quantity: 1}); !errors.Is(err, errNoLevelGain) {
		t.Fatalf("upgrade without a full level would consume items: %v", err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "exp-books", assets.WalletAmounts{assets.GoldCurrency: 100_000}, book(500)); err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "promotion", nil, assets.ItemStack{Key: "character-promotion", Quantity: 28}); err != nil {
		t.Fatal(err)
	}
	prices := s.growth.CharacterPrices[4]
	level := 1
	for stage := 0; stage <= leveling.Stages; stage++ {
		cap := (stage + 1) * leveling.LevelStep
		var need int64
		for _, price := range prices.Levels[level-1 : cap-1] {
			need += price.Experience
		}
		view, err := mutate(fmt.Sprintf("level-to-%d", cap), "experience", book(need/100+2))
		if err != nil || view.Level != cap || view.LevelLimit != cap || view.Experience != 0 || view.Change == nil {
			t.Fatalf("level cap %d and change did not settle: level=%d change=%+v (%v)", cap, view.Level, view.Change, err)
		}
		change, err := leveling.ExperienceFrom(s.growth.materials(leveling.CharacterTrack), view.Change.Items)
		overflow := (need/100+2)*100 - need
		if err != nil || change != overflow-overflow%25 {
			t.Fatalf("wrong change: %d for overflow %d (%v)", change, overflow, err)
		}
		health, err := combat.ReadHealth(ctx, store.DB(), owner.AccountID, owner.ID)
		if err != nil || health == nil || *health != view.Stats.MaxHealth {
			t.Fatalf("successful character levels did not heal: %v (%v)", health, err)
		}
		if stage == leveling.Stages {
			break
		}
		if stage == 0 {
			if _, err := mutate("player-gate", "breakthrough"); !errors.Is(err, errGrowthBreakthrough) {
				t.Fatalf("player level gate was bypassed: %v", err)
			}
			if _, err := store.DB().ExecContext(ctx, `UPDATE player_saves SET player_experience=$2,unlocked_world_level=8,world_level=8 WHERE account_id=$1`,
				owner.AccountID, s.progression.ExperienceThresholds[progression.MaxPlayerLevel-1]); err != nil {
				t.Fatal(err)
			}
		}
		lockHealth(15)
		unlocked, err := mutate(fmt.Sprintf("break-cap-%d", cap), "breakthrough")
		if err != nil || unlocked.Level != cap || unlocked.LevelLimit != cap+10 || unlocked.Stats != view.Stats {
			t.Fatalf("promotion changed actual level or attributes: %+v (%v)", unlocked.characterDetails, err)
		}
		health, err = combat.ReadHealth(ctx, store.DB(), owner.AccountID, owner.ID)
		if err != nil || health == nil || *health != 15 {
			t.Fatalf("promotion unexpectedly healed: %v (%v)", health, err)
		}
		level = cap
	}
	if _, err := mutate("above-max", "experience", book(1)); !errors.Is(err, errMaxCharacterLevel) {
		t.Fatalf("level 80 cap was bypassed: %v", err)
	}
}

func TestPostgresCharacterEquipmentConsumesUnlockedGearAndPreservesRankValue(t *testing.T) {
	store := testStore(t)
	s, owner, _ := progressionFixture(t, store)
	ctx := t.Context()
	teammate, err := store.CreateCharacter(ctx, owner.AccountID, "Partner", owner.Template, owner.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "rewards", assets.WalletAmounts{assets.GoldCurrency: 1000},
		assets.ItemStack{Key: "forest-supply", Quantity: 4}); err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "gear-exp", nil, assets.ItemStack{Key: "cone-exp-large", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	mutate := func(key string, request growthRequest, target any) {
		t.Helper()
		result, err := s.mutateGrowth(ctx, owner.AccountID, key, request)
		if err != nil || target != nil && json.Unmarshal(result, target) != nil {
			t.Fatalf("%s: %s (%v)", key, result, err)
		}
	}
	craft := func(key string) string {
		t.Helper()
		var gear growthGear
		mutate(key, growthRequest{Character: owner.ID, Operation: "equipment-craft", Item: "trail-emblem"}, &gear)
		return gear.InstanceID
	}
	wear := func(key, character, item string) {
		t.Helper()
		mutate(key, growthRequest{Character: character, Operation: "equipment", Slot: equipment.LightConeSlot, Item: item}, nil)
	}
	a, b, c, d := craft("cone-a"), craft("cone-b"), craft("cone-c"), craft("cone-d")
	mutate("level-source", growthRequest{Character: owner.ID, Operation: "equipment-upgrade", Item: a,
		Materials: []assets.ItemStack{{Key: "cone-exp-large", Quantity: 1}}}, nil)
	wear("wear-a", owner.ID, a)
	wear("move-a", teammate.ID, a)
	if view, err := s.characterGrowth(ctx, owner.AccountID, owner.ID); err != nil || len(view.Equipment) != 0 {
		t.Fatalf("transferred gear remained on the original wearer: %+v (%v)", view.Equipment, err)
	}
	wear("wear-a-again", owner.ID, a)
	wear("wear-b", teammate.ID, b)
	request := growthRequest{Character: teammate.ID, Operation: "equipment-upgrade", Item: b, Sources: []string{a}}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "locked-source", request); !errors.Is(err, backpack.ErrEquipmentLocked) {
		t.Fatalf("the equipped source accepted consumption while locked: %v", err)
	}
	unlocked := false
	mutate("unlock-a", growthRequest{Character: owner.ID, Operation: "equipment-lock", Item: a, Locked: &unlocked}, nil)
	for range 2 {
		var view growthView
		mutate("reuse-experience", request, &view)
		if len(view.Equipment) != 1 || view.Equipment[0].Level != 2 || view.Equipment[0].Experience != 35 || !view.Equipment[0].Locked {
			t.Fatalf("wrong retained experience or lock on the target: %+v", view.Equipment)
		}
	}
	if view, err := s.characterGrowth(ctx, owner.AccountID, owner.ID); err != nil || len(view.Equipment) != 0 {
		t.Fatalf("consumed gear left a slot reference: %+v (%v)", view.Equipment, err)
	}
	mutate("refine-source", growthRequest{Character: owner.ID, Operation: "equipment-refine", Item: c, Sources: []string{d}}, nil)
	var view growthView
	mutate("refine-target", growthRequest{Character: teammate.ID, Operation: "equipment-refine", Item: b, Sources: []string{c}}, &view)
	if len(view.Equipment) != 1 || view.Equipment[0].Refinement != 2 || view.Equipment[0].Level != 2 || view.Equipment[0].Experience != 35 {
		t.Fatalf("refinement did not preserve target growth and credit source rank: %+v", view.Equipment)
	}
	wallet, err := assets.ReadWallet(ctx, store.DB(), owner.ID)
	if err != nil || wallet[assets.GoldCurrency] != 952 {
		t.Fatalf("wrong upgrade and refinement gold total: %+v (%v)", wallet, err)
	}
}

func TestRelicRollsAndSetsUseTheHeldInstances(t *testing.T) {
	rules := DefaultGrowthRules()
	level := 1
	saved := roles.Save{Level: &level, Growth: roles.Growth{Equipment: make(map[string]string), Owned: make(map[string]assets.Equipment)}}
	for i, key := range []string{"ruin-charm", "ruins-relic-2", "ruins-relic-3", "ruins-relic-4", "wayfarer-relic-5", "wayfarer-relic-6"} {
		definition, _ := rules.equipment(key)
		id := fmt.Sprintf("relic-%d", i)
		saved.Growth.Equipment[definition.Slot] = id
		saved.Growth.Owned[id] = assets.Equipment{ID: id, Item: key, Level: 1, Category: assets.Relic, Data: definition.AssetDefinition().EquipmentData}
	}
	derived, err := rules.profile(saved, roles.TemplateSpec{Element: "ice"})
	if err != nil || *derived.Attributes.MaxHealth != 345 || *derived.Attributes.Damage != 26 {
		t.Fatalf("4+2 equipment did not trigger three independent effects: %+v (%v)", derived.Attributes, err)
	}
	item := saved.Growth.Owned["relic-0"]
	spec, _ := rules.equipment(item.Item)
	spec.Relic.Minor = []equipment.Affix{{Key: "attack", Weight: 1, Bonus: combat.GrowthBonus{Damage: 2}}}
	item.Data = spec.AssetDefinition().EquipmentData
	for _, level := range []int{1, 14, 15, 30, 45, 60, 80} {
		item.Level = level
		view, err := equipmentDetails(item, spec)
		wantMinor := min(4, level/15)
		if err != nil || len(view.Main) != 2 || view.Main[0].Key == view.Main[1].Key || len(view.Sub) != wantMinor {
			t.Fatalf("bad relic affix state at level %d: %+v (%v)", level, view, err)
		}
		for _, affix := range view.Sub {
			if affix.Key != "attack" || affix.Bonus.Damage != 2 {
				t.Fatalf("unlocked sub-affixes should repeat and stay at their configured value: %+v", view.Sub)
			}
		}
	}
}

func TestGrowthRejectsDuplicateGearReferencesInSave(t *testing.T) {
	_, err := roles.Read(characters.Profile{Save: characters.Save{Data: json.RawMessage(
		`{"growth":{"equipment":{"light-cone":"same-gear","relic-1":"same-gear"}}}`)}})
	if err == nil {
		t.Fatal("invalid save reused the same gear instance")
	}
}
