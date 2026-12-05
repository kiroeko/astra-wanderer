package quests

import (
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type Reward struct {
	Items             []assets.ItemStack   `json:"items,omitempty"`
	Currencies        assets.WalletAmounts `json:"currencies,omitempty"`
	CharacterTemplate string               `json:"character_template,omitempty"`
}

func (r Reward) valid() bool {
	return (len(r.Items) != 0 || len(r.Currencies) != 0 || r.CharacterTemplate != "") &&
		(r.CharacterTemplate == "" || keys.Valid(r.CharacterTemplate, 64)) &&
		(len(r.Items) == 0 || backpack.ValidRewardItems(r.Items)) &&
		(len(r.Currencies) == 0 || assets.ValidBundle(r.Currencies, assets.ItemStack{}))
}

func (r *Reward) clone() *Reward {
	if r == nil {
		return nil
	}
	return &Reward{Items: slices.Clone(r.Items), Currencies: maps.Clone(r.Currencies), CharacterTemplate: r.CharacterTemplate}
}

func (r Reward) BundleWithAcquisition(character roles.AcquisitionReceipt) assets.RewardBundle {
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

// RewardReceipt is the committed asset change shown by the client.
type RewardReceipt struct {
	assets.Delivery
	GrantedAt time.Time                 `json:"granted_at"`
	Character *roles.AcquisitionReceipt `json:"character,omitempty"`
}
