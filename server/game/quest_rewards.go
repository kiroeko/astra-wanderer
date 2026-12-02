package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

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
		(len(r.Items) == 0 || validRewardItems(r.Items)) &&
		(len(r.Currencies) == 0 || assets.ValidBundle(r.Currencies, assets.ItemStack{}))
}

func (r *QuestReward) clone() *QuestReward {
	if r == nil {
		return nil
	}
	return &QuestReward{Items: slices.Clone(r.Items), Currencies: maps.Clone(r.Currencies), CharacterTemplate: r.CharacterTemplate}
}

// QuestRewardReceipt is the committed asset change shown by the client.
type QuestRewardReceipt struct {
	assets.Delivery
	GrantedAt time.Time           `json:"granted_at"`
	Character *acquisitionReceipt `json:"character,omitempty"`
}

func (s *Service) grantQuestReward(ctx context.Context, tx *sql.Tx, writer assets.Writer, account string,
	quest QuestDefinition, attempt int64) (*QuestRewardReceipt, error) {
	if quest.Reward == nil {
		return nil, nil
	}
	receipt := fmt.Sprintf("%s/%d", quest.Key, attempt)
	granted := &QuestRewardReceipt{GrantedAt: time.Now().UTC()}
	if len(quest.Reward.Currencies)+len(quest.Reward.Items) > 0 {
		delivery, err := writer.DeliverReward(ctx, assets.GoldCurrency, "quest", receipt, quest.Reward.Currencies, quest.Reward.Items)
		if err != nil {
			return nil, err
		}
		granted.Delivery = delivery
	}
	if key := quest.Reward.CharacterTemplate; key != "" {
		spec, found := s.templates.lookup(key)
		if !found {
			return nil, postgres.ErrInvalid
		}
		character, err := s.grantCharacter(ctx, tx, writer, account, "quest-character", growthReceipt(receipt, 0), spec)
		if err != nil {
			return nil, err
		}
		granted.Character = &character
	}
	raw, err := json.Marshal(granted)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_quests SET reward_receipt=$3::jsonb WHERE account_id=$1 AND quest_key=$2`, account, quest.Key, raw)
	return granted, err
}
