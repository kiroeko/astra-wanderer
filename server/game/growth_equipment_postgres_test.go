package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresEquipmentSlotsFollowFormationsAndDestroyedInstances(t *testing.T) {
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
	view := func(id string) growthView {
		t.Helper()
		result, err := s.characterGrowth(ctx, owner.AccountID, owner.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	field := mutate("field", growthRequest{Operation: "equipment-preset", Name: "Field"}).EquipmentPreset
	if again := mutate("field", growthRequest{Operation: "equipment-preset", Name: "Field"}); again.EquipmentPreset != field {
		t.Fatalf("preset replay changed its identity: %+v", again)
	}
	rest := mutate("rest", growthRequest{Operation: "equipment-preset", Name: "Rest"}).EquipmentPreset
	equip := growthRequest{Operation: "equipment", Slot: "badge", Item: "trail-emblem"}
	crafted := mutate("craft-emblem", equip)
	if len(crafted.Equipment) != 1 || crafted.Equipment[0].Level != 1 || crafted.EquipmentPreset != defaultEquipmentPreset ||
		field == rest || field == defaultEquipmentPreset || rest == defaultEquipmentPreset {
		t.Fatalf("missing empty presets or crafted instance: %+v", crafted)
	}
	instance := crafted.Equipment[0].InstanceID
	makeFormation := func(name, item string) (Formation, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (Formation, error) {
			if err := lockFormationSave(ctx, tx, owner.AccountID); err != nil {
				return Formation{}, err
			}
			return writeFormation(ctx, tx, owner.AccountID, Formation{Name: name, Characters: []string{owner.ID},
				EquipmentOverrides: map[string]map[string]string{owner.ID: {"badge": item}}})
		})
	}
	if _, err := makeFormation("Invalid", "unowned"); !errors.Is(err, postgres.ErrInvalid) {
		t.Fatalf("a team accepted an unowned instance: %v", err)
	}
	fieldTeam, err := makeFormation("Field team", instance)
	if err != nil {
		t.Fatal(err)
	}
	restTeam, err := makeFormation("Rest team", "")
	if err != nil {
		t.Fatal(err)
	}
	selectTeam := func(formation Formation) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if err := lockFormationSave(ctx, tx, owner.AccountID); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, s.selectCampaignFormation(ctx, tx, owner.AccountID, formation, save)
		}); err != nil {
			t.Fatal(err)
		}
	}
	selectTeam(fieldTeam)
	if current := view(""); current.EquipmentPreset != defaultEquipmentPreset || len(current.Equipment) != 1 {
		t.Fatalf("the selected team overrode the character's own default editor: %+v", current)
	}
	if fitted := mutate("fit-field", growthRequest{Operation: "equipment", Slot: "badge", Item: "trail-emblem", Preset: field}); fitted.EquipmentPreset != field || len(fitted.Equipment) != 1 || fitted.Equipment[0].InstanceID != instance {
		t.Fatalf("equipping a named preset did not reuse the instance: %+v", fitted)
	}
	upgrade := growthRequest{Character: owner.ID, Operation: "equipment-upgrade", Item: instance}
	for range 2 {
		if grown := mutate("upgrade-emblem", upgrade); len(grown.Equipment) != 1 || grown.Equipment[0].Level != 2 ||
			grown.Stats.AttackDamage != 16 || grown.Experience != 0 {
			t.Fatalf("an upgrade failed to change the shared instance exactly once: %+v", grown)
		}
	}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "upgrade-without-materials", upgrade); !errors.Is(err, errGrowthMaterial) {
		t.Fatalf("upgrade used unavailable materials: %v", err)
	}
	if other := view(defaultEquipmentPreset); len(other.Equipment) != 1 || other.Stats.AttackDamage != 16 || other.Equipment[0].Level != 2 {
		t.Fatalf("an instance upgrade was not visible from both presets: %+v", other)
	}
	finishFixtureTutorial(t, store, owner.AccountID)
	dungeon := Activity{Key: "forest-trial", ActivityRule: ActivityRule{Dungeon: &DungeonRule{}}}
	_, err = postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if err := writeShowcase(ctx, tx, owner.AccountID, []string{owner.ID}); err != nil {
			return struct{}{}, err
		}
		selection := DungeonSelection{Slots: []DungeonSlot{{Character: owner.ID}}, EquipmentOverrides: fieldTeam.EquipmentOverrides}
		return struct{}{}, storeDungeonSelection(ctx, tx, dungeon, owner.AccountID, selection)
	})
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
		data, err := s.PrepareFormationAdmission(ctx, room, player, []byte(`{}`), "")
		var profile combat.PlayerProfile
		if err != nil || json.Unmarshal(data, &profile) != nil || profile.Formation == nil || len(profile.Formation.Members) != 1 ||
			profile.Formation.Members[0].Profile.Attributes.Damage == nil || *profile.Formation.Members[0].Profile.Attributes.Damage != want {
			t.Fatalf("wrong damage for selected team: %s (%v)", data, err)
		}
	}
	assertAdmission(owner, 16)
	selectTeam(restTeam)
	assertAdmission(owner, 10)
	assertDungeonDamage(16)
	if err := bag.CreditReward(ctx, owner.ID, "test", "charm-material", nil, assets.ItemStack{Key: "ruins-token", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	mutate("craft-charm", growthRequest{Operation: "equipment", Slot: "accessory", Item: "ruin-charm"})
	public, err := s.showcasedCharacter(ctx, owner.AccountID, owner.ID)
	if err != nil || public.Stats.AttackDamage != 10 || len(public.Equipment) != 1 || public.Equipment[0].Slot != "accessory" {
		t.Fatalf("showcase did not combine the active team's empty badge and the updated default accessory: %+v (%v)", public, err)
	}
	mutate("remove-charm", growthRequest{Operation: "equipment", Slot: "accessory"})
	selectTeam(fieldTeam)
	archive, err := store.ExportAccount(ctx, owner.AccountID, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	start := PlayerStart{mode: save.WorldMode, quests: s.quests, worldPolicies: s.worldPolicies}
	plan, err := start.PrepareAccountImportData(archive.GameData, []string{owner.ID})
	if err != nil || plan.Apply == nil {
		t.Fatalf("cannot prepare team archive: %v", err)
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
	importedCard, err := readPlayerCard(ctx, store.DB(), importAccount.ID)
	if err != nil || len(importedCard.Showcase) != showcaseSize || importedCard.Showcase[0] != imported.ID {
		t.Fatalf("archive did not remap the showcase character: %+v (%v)", importedCard, err)
	}
	importedDungeon, err := s.dungeonSelection(ctx, store.DB(), dungeon, importAccount.ID)
	if err != nil || len(importedDungeon.Slots) != 1 || importedDungeon.Slots[0].Character != imported.ID ||
		importedDungeon.EquipmentOverrides[imported.ID]["badge"] != instance {
		t.Fatalf("archive did not remap the independent dungeon equipment: %+v (%v)", importedDungeon, err)
	}
	destroy := growthRequest{Character: owner.ID, Operation: "equipment-destroy", Item: instance}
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
	for _, preset := range []string{defaultEquipmentPreset, field, rest} {
		if result := view(preset); result.EquipmentPreset != preset || len(result.Equipment) != 0 || result.Options[0].Owned {
			t.Fatalf("destroy left a stale reference in %s: %+v", preset, result)
		}
	}
	assertAdmission(owner, 10)
	assertDungeonDamage(10)
	updatedTeam, err := readFormation(ctx, store.DB(), owner.AccountID, fieldTeam.ID)
	if value, found := updatedTeam.EquipmentOverrides[owner.ID]["badge"]; err != nil || !found || value != "" {
		t.Fatalf("destroy did not retain an explicitly empty team slot: %+v (%v)", updatedTeam, err)
	}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "upgrade-destroyed", upgrade); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("the destroyed equipment still accepted a mutation: %v", err)
	}
}
