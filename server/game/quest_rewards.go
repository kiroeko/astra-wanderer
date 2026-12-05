package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func (s *Service) grantQuestReward(ctx context.Context, tx *sql.Tx, writer assets.Writer, account string,
	quest quests.Definition, attempt int64, experience assets.WalletBalances) (*quests.RewardReceipt, error) {
	if quest.Reward == nil && len(experience) == 0 {
		return nil, nil
	}
	var authored quests.Reward
	if quest.Reward != nil {
		authored = *quest.Reward
	}
	receipt := fmt.Sprintf("%s/%d", quest.Key, attempt)
	granted := &quests.RewardReceipt{GrantedAt: time.Now().UTC()}
	var conversion roles.AcquisitionReceipt
	if key := authored.CharacterTemplate; key != "" {
		spec, found := s.templates.Lookup(key)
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
	reward := authored.BundleWithAcquisition(conversion)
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
			granted.Character.ApplyDelivery(delivery)
		}
	}
	raw, err := json.Marshal(granted)
	if err != nil {
		return nil, err
	}
	err = quests.WriteRewardReceiptTx(ctx, tx, account, quest.Key, raw)
	return granted, err
}
