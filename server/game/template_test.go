package game

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestAcquisitionInventoryRequiresRepeatableRewards(t *testing.T) {
	templates, err := roles.NewTemplateCatalog([]roles.TemplateSpec{{Key: "hero", Name: "Hero", Initial: []byte(`{}`)}})
	if err != nil {
		t.Fatal(err)
	}
	growth := DefaultGrowthRules()
	template, _ := templates.Lookup("hero")
	for _, item := range []string{template.ConstellationMaterial, growth.DuplicateOverflow.DrawItem} {
		start, err := (PlayerStart{}).WithInventory(&assets.InventoryRules{
			Items: map[string]assets.ItemDefinition{item: {Category: assets.Important}},
		}, growth)
		if err != nil {
			t.Fatal(err)
		}
		if err := start.ValidateAcquisitionInventory(templates, growth.DuplicateOverflow); err == nil {
			t.Fatalf("unique item %q was allowed as a repeated acquisition reward", item)
		}
	}
	if err := (PlayerStart{}).ValidateAcquisitionInventory(templates, growth.DuplicateOverflow); err != nil {
		t.Fatalf("the default stackable materials did not pass validation: %v", err)
	}
	for _, item := range []string{template.ConstellationMaterial, growth.DuplicateOverflow.DrawItem} {
		reward := &quests.Reward{CharacterTemplate: template.Key, Items: []assets.ItemStack{{Key: item, Quantity: assets.StackLimit}}}
		start := PlayerStart{quests: quests.Catalog{{Key: "reward-with-hero", Reward: reward}}}
		if err := start.ValidateAcquisitionInventory(templates, growth.DuplicateOverflow); err == nil {
			t.Fatalf("adding a repeat %q to a full quest stack should be rejected at startup", item)
		}
		reward.Items[0].Quantity--
		if err := start.ValidateAcquisitionInventory(templates, growth.DuplicateOverflow); err != nil {
			t.Fatalf("a valid stack after conversion was rejected: %v", err)
		}
	}
}

func TestTemplateCatalogKeepsIndependentProjections(t *testing.T) {
	const initial = `{"level":1,"attributes":{"attack_damage":0},"designer":{"note":"kept"}}`
	specs := []roles.TemplateSpec{{Key: "starter", Name: "Starter", Initial: []byte(`{}`)},
		{Key: "scout", Name: "Scout", Initial: []byte(initial), ProjectileActions: []uint32{9, 8},
			UnlockCost: &backend.ItemStack{Key: "mark", Quantity: 2}}}
	catalog, err := roles.NewTemplateCatalog(specs)
	if err != nil {
		t.Fatal(err)
	}
	specs[1].Initial[0] = '['
	specs[1].ProjectileActions[0] = 12
	specs[1].UnlockCost.Quantity = 999
	public := catalog.Public()
	definitions := catalog.Definitions()
	public[1].Initial[0] = '['
	definitions[1].Initial[0] = '['
	definitions[1].ProjectileActions[0] = 12
	definitions[1].UnlockCost.Quantity = 999
	current := catalog.Definitions()[1]
	if string(current.Initial) != initial || current.UnlockCost.Quantity != 2 || !slices.Equal(current.ProjectileActions, []uint32{8, 9}) {
		t.Fatalf("external modification changed the trusted template: %+v", current)
	}
	public = catalog.Public()
	var view map[string]any
	encoded, err := json.Marshal(public[1])
	if err != nil || json.Unmarshal(encoded, &view) != nil || view["requires_acquisition"] != true || len(view) != 3 {
		t.Fatalf("public projection disclosed tools-only data: %s, %v", encoded, err)
	}
}

func TestCharacterAdmissionsShareEffectiveAttributesAndGrantAuthority(t *testing.T) {
	templates, err := roles.NewTemplateCatalog([]roles.TemplateSpec{{Key: "hero", Name: "Hero", Initial: []byte(`{}`), ProjectileActions: []uint32{9}}})
	if err != nil {
		t.Fatal(err)
	}
	const data = `{"level":2,"attributes":{"attack_damage":0},"positions":{"field":{"x":3,"z":5}},"projectile_actions":[375]}`
	character := characters.Profile{Template: "hero", Save: characters.Save{Data: []byte(data)}}
	rules := DefaultGrowthRules()
	public, _ := PositionProgress("field", templates, rules)
	personal := PersonalPositionAdmission(templates, rules)
	read := func(data []byte, err error) combat.PlayerProfile {
		t.Helper()
		var profile combat.PlayerProfile
		if err != nil || json.Unmarshal(data, &profile) != nil || profile.Validate() != nil ||
			profile.Attributes.MaxHealth == nil || profile.Attributes.Damage == nil || profile.Attributes.MoveSpeed == nil || profile.Attributes.Range == nil ||
			*profile.Attributes.MaxHealth != 205 || *profile.Attributes.Damage != 1 ||
			*profile.Attributes.MoveSpeed != 80 || *profile.Attributes.Range != 1000 || !slices.Equal(profile.ProjectileActions, []uint32{8, 9}) {
			t.Fatalf("admission did not resolve template grants and instance attributes: %s, %v", data, err)
		}
		return profile
	}
	if got := read(public(character)).Spawn; got == nil || got.X != 3 || got.Z != 5 {
		t.Fatalf("public admission did not use the saved map location: %+v", got)
	}
	if got := read(personal(character, &backend.PersonalPosition{X: 14, Z: 9})).Spawn; got == nil || got.X != 14 || got.Z != 9 {
		t.Fatalf("personal admission did not use the world location: %+v", got)
	}
}
