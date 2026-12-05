package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/equipment"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresLightConeUsesPathAndIgnoresAttackElement(t *testing.T) {
	store := testStore(t)
	s, owner, _ := progressionFixture(t, store)
	ctx := t.Context()
	initial := json.RawMessage(`{"level":1}`)
	templates, err := roles.NewTemplateCatalog(append(s.templates.Definitions(),
		roles.TemplateSpec{Key: "fire-vanguard", Name: "Fire vanguard", Initial: initial, Element: "fire", Path: "vanguard"},
		roles.TemplateSpec{Key: "ice-ranger", Name: "Ice ranger", Initial: initial, Element: "ice", Path: "ranger"}))
	if err != nil {
		t.Fatal(err)
	}
	s.templates = templates
	gearOwner, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := gearOwner.CreditReward(ctx, owner.ID, "test", "light-cone-path", nil,
		assets.ItemStack{Key: "forest-supply", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	data, err := s.mutateGrowth(ctx, owner.AccountID, "path-craft", growthRequest{Character: owner.ID, Operation: "equipment-craft", Item: "trail-emblem"})
	var lightCone growthGear
	if err != nil || json.Unmarshal(data, &lightCone) != nil || lightCone.Path != "vanguard" || lightCone.InstanceID == "" {
		t.Fatalf("craft light cone: %s (%v)", data, err)
	}
	for _, template := range []string{"ice-ranger", "fire-vanguard"} {
		character, err := store.CreateCharacter(ctx, owner.AccountID, template, template, initial)
		if err != nil {
			t.Fatal(err)
		}
		data, err := s.mutateGrowth(ctx, owner.AccountID, template, growthRequest{Character: character.ID, Operation: "equipment",
			Slot: equipment.LightConeSlot, Item: lightCone.InstanceID})
		if template == "ice-ranger" {
			if !errors.Is(err, postgres.ErrInvalid) {
				t.Fatalf("same element but different path should be rejected: %v", err)
			}
			continue
		}
		var view growthView
		if err != nil || json.Unmarshal(data, &view) != nil || view.Path != "vanguard" || view.Element != "fire" ||
			len(view.Equipment) != 1 || view.Equipment[0].InstanceID != lightCone.InstanceID {
			t.Fatalf("same path with different element did not fit: %s (%v)", data, err)
		}
	}
}

func TestPostgresFirstEquipmentPreservesCharacterHealth(t *testing.T) {
	store := testStore(t)
	s, player, _ := progressionFixture(t, store)
	ctx := t.Context()
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, player.ID, "test", "relic-material", nil,
		assets.ItemStack{Key: "ruins-token", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	mutate := func(key string, request growthRequest) json.RawMessage {
		t.Helper()
		request.Character = player.ID
		result, err := s.mutateGrowth(ctx, player.AccountID, key, request)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	var gear growthGear
	if err := json.Unmarshal(mutate("craft", growthRequest{Operation: "equipment-craft", Item: "ruin-charm"}), &gear); err != nil {
		t.Fatal(err)
	}
	preset, err := formations.Read(ctx, store.DB(), player.AccountID, "")
	if err != nil {
		t.Fatal(err)
	}
	fighter := func() combat.PlayerProfile {
		t.Helper()
		prepared, err := s.formationAdmission(ctx, store.DB(), player.AccountID, preset, player.ID)
		if err != nil {
			t.Fatal(err)
		}
		return prepared.Members[0].Profile
	}
	baseline := fighter()
	if baseline.Health != nil {
		t.Fatal("expected a character who has never entered combat")
	}
	baseMaximum := *baseline.Attributes.MaxHealth
	apply := func(key, instance string, wantHealth, wantMaximum int32) {
		t.Helper()
		mutate(key, growthRequest{Operation: "equipment", Slot: gear.Slot, Item: instance})
		result := fighter()
		if result.Health == nil || *result.Health != wantHealth || *result.Attributes.MaxHealth != wantMaximum {
			t.Fatalf("%s: wrong admitted health, got %+v, want %d/%d", key, result, wantHealth, wantMaximum)
		}
	}
	setHealth := func(health int32) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, combat.WriteHealthTx(ctx, tx, player.AccountID, player.ID, health)
		}); err != nil {
			t.Fatal(err)
		}
	}
	apply("first-equip", gear.InstanceID, baseMaximum, baseMaximum+20)
	apply("first-equip", gear.InstanceID, baseMaximum, baseMaximum+20)
	setHealth(baseMaximum + 15)
	apply("remove", "", baseMaximum, baseMaximum)
	setHealth(0)
	apply("downed-equip", gear.InstanceID, 0, baseMaximum+20)
}

func TestPostgresCharacterEquipmentIsSharedByFormations(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	ctx := t.Context()
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "craft-materials", nil, assets.ItemStack{Key: "forest-supply", Quantity: 3}); err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "cone-experience", assets.WalletAmounts{assets.GoldCurrency: 100},
		assets.ItemStack{Key: "cone-exp-large", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	mutate := func(key string, request growthRequest) growthView {
		t.Helper()
		request.Character = owner.ID
		result, err := s.mutateGrowth(ctx, owner.AccountID, key, request)
		var view growthView
		if err != nil || json.Unmarshal(result, &view) != nil {
			t.Fatalf("%s failed: %s (%v)", key, result, err)
		}
		return view
	}
	view := func() growthView {
		t.Helper()
		result, err := s.characterGrowth(ctx, owner.AccountID, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	raw, err := s.mutateGrowth(ctx, owner.AccountID, "craft-only", growthRequest{Character: owner.ID, Operation: "equipment-craft", Item: "trail-emblem"})
	var gear growthGear
	if err != nil || json.Unmarshal(raw, &gear) != nil || gear.InstanceID == "" {
		t.Fatalf("craft failed: %s (%v)", raw, err)
	}
	if detail, err := s.growthEquipmentDetails(ctx, owner.AccountID, gear.InstanceID); err != nil || detail.Locked ||
		detail.Level != 1 || detail.NextLevel == nil || detail.NextLevel.Experience != 75 || detail.MaterialExperience != 25 ||
		detail.NextBreakthrough == nil || detail.NextBreakthrough.Level != 10 || len(detail.RefinementGold) != equipment.MaxRefinement {
		t.Fatalf("unequipped instance is missing its growth preview: %+v (%v)", detail, err)
	}
	equip := growthRequest{Operation: "equipment", Slot: equipment.LightConeSlot, Item: gear.InstanceID}
	crafted := mutate("craft-emblem", equip)
	if len(crafted.Equipment) != 1 || crafted.Equipment[0].Level != 1 || crafted.Stats.AttackDamage != 15 {
		t.Fatalf("crafting did not equip the character: %+v", crafted)
	}
	instance := crafted.Equipment[0].InstanceID
	fieldTeam, err := formations.Read(ctx, store.DB(), owner.AccountID, "")
	if err != nil {
		t.Fatal(err)
	}
	restTeam, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (formations.Preset, error) {
		if err := formations.LockSaveTx(ctx, tx, owner.AccountID); err != nil {
			return formations.Preset{}, err
		}
		return formations.SaveTx(ctx, tx, owner.AccountID, formations.Preset{Name: "Rest team", Characters: []string{owner.ID}})
	})
	if err != nil {
		t.Fatal(err)
	}
	selectTeam := func(formation formations.Preset) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if err := formations.LockSaveTx(ctx, tx, owner.AccountID); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, s.selectCampaignFormation(ctx, tx, owner.AccountID, formation, save)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if removed := mutate("remove-emblem", growthRequest{Operation: "equipment", Slot: equipment.LightConeSlot}); len(removed.Equipment) != 0 || !removed.Options[0].Owned {
		t.Fatalf("unequipping removed the owned equipment: %+v", removed)
	}
	if fitted := mutate("equip-instance", growthRequest{Operation: "equipment", Slot: equipment.LightConeSlot, Item: instance}); len(fitted.Equipment) != 1 || fitted.Equipment[0].InstanceID != instance {
		t.Fatalf("equipping did not reuse the owned instance: %+v", fitted)
	}
	upgrade := growthRequest{Character: owner.ID, Operation: "equipment-upgrade", Item: instance,
		Materials: []assets.ItemStack{{Key: "cone-exp-large", Quantity: 1}}}
	for range 2 {
		if grown := mutate("upgrade-emblem", upgrade); len(grown.Equipment) != 1 || grown.Equipment[0].Level != 2 ||
			grown.Stats.AttackDamage != 16 || grown.Experience != 0 {
			t.Fatalf("an upgrade failed to change the shared instance exactly once: %+v", grown)
		}
	}
	if detail, err := s.growthEquipmentDetails(ctx, owner.AccountID, instance); err != nil || !detail.Locked ||
		detail.Level != 2 || detail.Experience != 25 || detail.MaterialExperience != 110 {
		t.Fatalf("owned instance has the wrong inherited experience value: %+v (%v)", detail, err)
	}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "upgrade-without-materials", upgrade); !errors.Is(err, errGrowthMaterial) {
		t.Fatalf("upgrade used unavailable materials: %v", err)
	}
	finishFixtureTutorial(t, store, owner.AccountID)
	dungeon := Activity{Key: "forest-trial", ActivityRule: ActivityRule{Dungeon: &dungeons.Rule{}}}
	showcase := []string{owner.ID}
	_, err = s.profiles.Update(ctx, store.DB(), fixtureGameSession(t, store, owner.AccountID).Identity, profile.Edit{Showcase: &showcase})
	if err != nil {
		t.Fatal(err)
	}
	assertDungeonDamage := func(want int32) {
		t.Helper()
		data, err := s.prepareDungeonFormation(ctx, store.DB(), dungeon, owner.AccountID, combat.PlayerProfile{}, nil)
		var profile combat.PlayerProfile
		if err != nil || json.Unmarshal(data, &profile) != nil || profile.Formation == nil || len(profile.Formation.Members) != 1 ||
			profile.Formation.Members[0].Profile.Attributes.Damage == nil || *profile.Formation.Members[0].Profile.Attributes.Damage != want {
			t.Fatalf("wrong damage for the dungeon's own lineup: %s (%v)", data, err)
		}
	}
	assertAdmission := func(player characters.Profile, want int32) {
		t.Helper()
		room := directory.RoomView{CreateRoom: directory.CreateRoom{Mode: save.WorldMode, Personal: true}}
		data, err := s.PrepareFormationAdmission(ctx, room, player, []byte(`{}`), "", nil)
		var profile combat.PlayerProfile
		if err != nil || json.Unmarshal(data, &profile) != nil || profile.Formation == nil || len(profile.Formation.Members) != 1 ||
			profile.Formation.Members[0].Profile.Attributes.Damage == nil || *profile.Formation.Members[0].Profile.Attributes.Damage != want {
			t.Fatalf("wrong damage for selected team: %s (%v)", data, err)
		}
	}
	assertAdmission(owner, 16)
	selectTeam(restTeam)
	assertAdmission(owner, 16)
	assertDungeonDamage(16)
	public, err := profile.ReadShowcaseCharacter(ctx, store.DB(), owner.AccountID, owner.ID, s.describeShowcasedCharacter)
	if err != nil || public.Stats.AttackDamage != 16 || len(public.Equipment) != 1 || public.Equipment[0].InstanceID != instance {
		t.Fatalf("showcase did not use the character's actual equipment: %+v (%v)", public, err)
	}
	selectTeam(fieldTeam)
	archive, err := store.ExportAccount(ctx, owner.AccountID, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	start := PlayerStart{mode: save.WorldMode, quests: s.quests, worldPolicies: s.worldPolicies}
	plan, err := start.PrepareAccountImportData(archive.GameData, []string{owner.ID})
	if err != nil || plan.Apply == nil {
		t.Fatalf("cannot prepare player archive: %v", err)
	}
	importAccount, err := store.CreateAccount(ctx, identity.PasswordRegistration{
		Username: strings.ToLower(rand.Text()), Password: rand.Text(), DisplayName: "Imported loadout",
	}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	current, err := store.Character(ctx, owner.AccountID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	imported, err := store.CreateCharacter(ctx, importAccount.ID, "Imported pilot", current.Template, current.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, plan.Apply(ctx, tx, importAccount.ID, map[string]string{owner.ID: imported.ID})
	}); err != nil {
		t.Fatal(err)
	}
	assertAdmission(imported.Profile, 16)
	importedCard, err := profile.ReadCard(ctx, store.DB(), importAccount.ID)
	if err != nil || len(importedCard.Showcase) != profile.ShowcaseSize || importedCard.Showcase[0] != imported.ID {
		t.Fatalf("archive did not remap the showcase character: %+v (%v)", importedCard, err)
	}
	importedGrowth, err := s.characterGrowth(ctx, importAccount.ID, imported.ID)
	if err != nil || len(importedGrowth.Equipment) != 1 || importedGrowth.Equipment[0].InstanceID != instance {
		t.Fatalf("archive did not restore the character's equipment: %+v (%v)", importedGrowth, err)
	}
	destroy := growthRequest{Character: owner.ID, Operation: "equipment-destroy", Item: instance}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "destroy-locked", destroy); !errors.Is(err, backpack.ErrEquipmentLocked) {
		t.Fatalf("equipped & locked gear was not protected: %v", err)
	}
	locked := false
	mutate("unlock-emblem", growthRequest{Operation: "equipment-lock", Item: instance, Locked: &locked})
	func() {
		if _, err := store.DB().ExecContext(ctx, `ALTER TABLE character_growth_actions ADD CONSTRAINT reject_destroy_receipt
			CHECK (request_id <> 'destroy-emblem') NOT VALID`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := store.DB().ExecContext(context.WithoutCancel(ctx), `ALTER TABLE character_growth_actions DROP CONSTRAINT reject_destroy_receipt`); err != nil {
				t.Error(err)
			}
		}()
		if _, err := s.mutateGrowth(ctx, owner.AccountID, "destroy-emblem", destroy); err == nil {
			t.Fatal("destroy succeeded without committing the receipt")
		}
		assertAdmission(owner, 16)
	}()
	for range 2 {
		if result := mutate("destroy-emblem", destroy); len(result.Equipment) != 0 || result.Stats.AttackDamage != 10 {
			t.Fatalf("destroy left the selected slot populated: %+v", result)
		}
	}
	if result := view(); len(result.Equipment) != 0 || result.Options[0].Owned {
		t.Fatalf("destroy left equipment in the character or backpack: %+v", result)
	}
	assertAdmission(owner, 10)
	assertDungeonDamage(10)
	if actual, err := store.Character(ctx, owner.AccountID, owner.ID); err != nil || strings.Contains(string(actual.Save.Data), instance) {
		t.Fatalf("destroy left a saved slot reference: %s (%v)", actual.Save.Data, err)
	}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "upgrade-destroyed", upgrade); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("the destroyed equipment still accepted a mutation: %v", err)
	}
}
