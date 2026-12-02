package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type QuestReward struct {
	Items      []assets.ItemStack   `json:"items,omitempty"`
	Currencies assets.WalletAmounts `json:"currencies,omitempty"`
}

func (r QuestReward) valid() bool {
	return (len(r.Items) != 0 || len(r.Currencies) != 0) &&
		(len(r.Items) == 0 || validRewardItems(r.Items)) &&
		(len(r.Currencies) == 0 || assets.ValidBundle(r.Currencies, assets.ItemStack{}))
}

func (r *QuestReward) clone() *QuestReward {
	if r == nil {
		return nil
	}
	return &QuestReward{Items: slices.Clone(r.Items), Currencies: maps.Clone(r.Currencies)}
}

// QuestRewardReceipt is the committed asset change shown by the client.
type QuestRewardReceipt struct {
	QuestReward
	GrantedAt time.Time `json:"granted_at"`
}

var errQuestRewardCapacity = &httpapi.HTTPError{Status: http.StatusConflict, Code: "quest_reward_capacity",
	Message: "free inventory or wallet space to finish the quest"}

func grantQuestReward(ctx context.Context, tx *sql.Tx, writer assets.Writer, account string,
	quest QuestDefinition, attempt int64) (*QuestRewardReceipt, error) {
	if quest.Reward == nil {
		return nil, nil
	}
	receipt := fmt.Sprintf("%s/%d/", quest.Key, attempt)
	if len(quest.Reward.Currencies) != 0 {
		if err := writer.CreditReward(ctx, assets.GoldCurrency, "quest", receipt+"wallet", quest.Reward.Currencies, assets.ItemStack{}); err != nil {
			return nil, err
		}
	}
	for _, item := range quest.Reward.Items {
		if err := writer.CreditReward(ctx, assets.GoldCurrency, "quest", receipt+"item/"+item.Key, nil, item); err != nil {
			return nil, err
		}
	}
	granted := &QuestRewardReceipt{QuestReward: *quest.Reward, GrantedAt: time.Now().UTC()}
	raw, err := json.Marshal(granted)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_quests SET reward_receipt=$3::jsonb WHERE account_id=$1 AND quest_key=$2`, account, quest.Key, raw)
	return granted, err
}
