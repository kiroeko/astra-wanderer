package game

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/game/mail"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (start PlayerStart) inventoryRules() assets.InventoryRules {
	rules, _ := start.inventory.Normalize()
	for _, food := range start.foodRules().Items {
		if _, exists := rules.Items[food.Item]; !exists {
			rules.Items[food.Item] = assets.ItemDefinition{Category: assets.Food}
		}
	}
	for source, title := range map[string]string{
		"quest": "任务奖励", "achievement": "成就奖励", "dungeon-reward": "秘境奖励", "boss-reward": "首领奖励",
		"collection": "探索奖励", "guard-reward": "战斗奖励", "encounter": "遭遇奖励", "shop": "商城兑换",
		"growth-change": "养成材料返还", "character-copy": "重复角色兑换", "player-xp": "满级经验兑换", "grant": "运营补偿",
	} {
		if _, customized := rules.MailTemplates[source]; !customized {
			rules.MailTemplates[source] = assets.MailText{Title: title, Body: "请在附件中领取本次发放的物品或货币。"}
		}
	}
	if start.profiles.RenameItem != "" && !start.profiles.DistributeRenameItem {
		item := rules.Definition(start.profiles.RenameItem)
		item.GrantDisabled = true
		rules.Items[start.profiles.RenameItem] = item
	}
	return rules
}

func (start PlayerStart) WithInventory(input *assets.InventoryRules, growth GrowthRules) (PlayerStart, error) {
	rules := assets.DefaultInventoryRules()
	if input != nil {
		var err error
		rules, err = input.Normalize()
		if err != nil {
			return PlayerStart{}, err
		}
	}
	for _, spec := range growth.Equipment {
		item, defined := rules.Items[spec.Key]
		if defined && item.Category != spec.Category() {
			return PlayerStart{}, fmt.Errorf("equipment %q must use category %s", spec.Key, spec.Category())
		}
		rules.Items[spec.Key] = spec.AssetDefinition()
	}
	for _, material := range growth.ExperienceMaterials {
		if rules.Definition(material.Key).Category != assets.Material {
			return PlayerStart{}, fmt.Errorf("experience item %q must be a backpack material", material.Key)
		}
	}
	start.inventory = rules
	return start, nil
}

func (start PlayerStart) ValidateAcquisitionInventory(templates roles.TemplateCatalog, overflow roles.DuplicateOverflowSpec) error {
	rules := start.inventoryRules()
	check := func(key string) error {
		definition := rules.Definition(key)
		if definition.GrantDisabled || definition.Category != assets.Material && definition.Category != assets.Food {
			return fmt.Errorf("repeatable character reward %q must be an available stackable item", key)
		}
		return nil
	}
	for _, template := range templates.Definitions() {
		if template.ConstellationMaterial != "" {
			if err := check(template.ConstellationMaterial); err != nil {
				return fmt.Errorf("template %q: %w", template.Key, err)
			}
		}
	}
	if err := check(overflow.DrawItem); err != nil {
		return err
	}
	for _, quest := range start.quests {
		if quest.Reward == nil || quest.Reward.CharacterTemplate == "" {
			continue
		}
		key := quest.Reward.CharacterTemplate
		template, found := templates.Lookup(key)
		if !found {
			return fmt.Errorf("quest %q names unknown character template %q", quest.Key, key)
		}
		for _, conversion := range []roles.AcquisitionReceipt{
			{Item: &assets.ItemStack{Key: template.ConstellationMaterial, Quantity: 1}},
			{Item: &assets.ItemStack{Key: overflow.DrawItem, Quantity: 1}, Currency: overflow.Currency, Points: overflow.Points},
		} {
			if err := rules.ValidateReward(quest.Reward.BundleWithAcquisition(conversion)); err != nil {
				return fmt.Errorf("quest %q reward with a repeated character: %w", quest.Key, err)
			}
		}
	}
	return nil
}

func (start PlayerStart) PrepareInventory(ctx context.Context, db *sql.DB) error {
	return assets.ConfigureInventory(ctx, db, start.inventoryRules())
}

func (s *Service) destroyBackpackEquipment(ctx context.Context, user identity.Identity, instance, request string) error {
	character, err := assets.AccountBackpack(ctx, s.Store.DB(), user.ID)
	if err != nil {
		return err
	}
	_, err = s.executeGrowth(ctx, user.ID, growthReceipt("inventory-destroy/"+request, 0),
		growthRequest{Character: character, Operation: "equipment-destroy", Item: instance},
		growthAuthority{caller: &user, inventoryReceipt: request})
	return err
}

func (s *Service) PruneInventoryMail(ctx context.Context) error {
	return mail.PruneExpired(ctx, s.Store.DB())
}
