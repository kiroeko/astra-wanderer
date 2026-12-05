package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type QuestReward struct {
	Items             []assets.ItemStack   `json:"items,omitempty"`
	Currencies        assets.WalletAmounts `json:"currencies,omitempty"`
	CharacterTemplate string               `json:"character_template,omitempty"`
}

func (r QuestReward) valid() bool {
	return (len(r.Items) != 0 || len(r.Currencies) != 0 || r.CharacterTemplate != "") &&
		(r.CharacterTemplate == "" || keys.Valid(r.CharacterTemplate, 64)) &&
		(len(r.Items) == 0 || backpack.ValidRewardItems(r.Items)) &&
		(len(r.Currencies) == 0 || assets.ValidBundle(r.Currencies, assets.ItemStack{}))
}

func (r *QuestReward) clone() *QuestReward {
	if r == nil {
		return nil
	}
	return &QuestReward{Items: slices.Clone(r.Items), Currencies: maps.Clone(r.Currencies), CharacterTemplate: r.CharacterTemplate}
}

func (r QuestReward) bundleWithAcquisition(character acquisitionReceipt) assets.RewardBundle {
	reward := assets.RewardBundle{Items: r.Items, Currencies: make(assets.WalletBalances, len(r.Currencies))}
	for key, amount := range r.Currencies {
		reward.Currencies[key] = uint64(amount)
	}
	if character.Item != nil {
		reward.Items = slices.Clone(r.Items)
		index := slices.IndexFunc(reward.Items, func(item assets.ItemStack) bool { return item.Key == character.Item.Key })
		if index < 0 {
			reward.Items = append(reward.Items, *character.Item)
		} else {
			reward.Items[index].Quantity += character.Item.Quantity
		}
	}
	if character.Points != 0 {
		reward.Currencies[character.Currency] += uint64(character.Points)
	}
	return reward
}

// QuestRewardReceipt is the committed asset change shown by the client.
type QuestRewardReceipt struct {
	assets.Delivery
	GrantedAt time.Time           `json:"granted_at"`
	Character *acquisitionReceipt `json:"character,omitempty"`
}

func (s *Service) grantQuestReward(ctx context.Context, tx *sql.Tx, writer assets.Writer, account string,
	quest QuestDefinition, attempt int64, experience assets.WalletBalances) (*QuestRewardReceipt, error) {
	if quest.Reward == nil && len(experience) == 0 {
		return nil, nil
	}
	var authored QuestReward
	if quest.Reward != nil {
		authored = *quest.Reward
	}
	receipt := fmt.Sprintf("%s/%d", quest.Key, attempt)
	granted := &QuestRewardReceipt{GrantedAt: time.Now().UTC()}
	var conversion acquisitionReceipt
	if key := authored.CharacterTemplate; key != "" {
		spec, found := s.templates.lookup(key)
		if !found {
			return nil, postgres.ErrInvalid
		}
		character, err := s.recordCharacterAcquisition(ctx, tx, account, spec)
		if err != nil {
			return nil, err
		}
		conversion = character
		granted.Character = &conversion
	}
	reward := authored.bundleWithAcquisition(conversion)
	for key, amount := range experience {
		if math.MaxUint64-reward.Currencies[key] < amount {
			return nil, assets.ErrInvalid
		}
		reward.Currencies[key] += amount
	}
	if len(reward.Currencies)+len(reward.Items) > 0 {
		delivery, err := writer.Deliver(ctx, assets.GoldCurrency, "quest", receipt, reward)
		if err != nil {
			return nil, err
		}
		granted.Delivery = delivery
		if granted.Character != nil {
			granted.Character.applyDelivery(delivery)
		}
	}
	raw, err := json.Marshal(granted)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_quests SET reward_receipt=$3::jsonb WHERE account_id=$1 AND quest_key=$2`, account, quest.Key, raw)
	return granted, err
}
