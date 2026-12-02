package game

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type QuestStepItem struct {
	Key      string `json:"key"`
	Quantity int64  `json:"quantity"`
	Consume  bool   `json:"consume,omitempty"`
}

var errQuestItemsMissing = &httpapi.HTTPError{Status: http.StatusConflict, Code: "quest_items_missing",
	Message: "the required items are unavailable in the account backpack"}

func validQuestStepItems(items []QuestStepItem, inventory assets.InventoryRules) bool {
	if len(items) > 16 {
		return false
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !keys.Valid(item.Key, 64) || seen[item.Key] || item.Quantity <= 0 || item.Quantity > assets.StackLimit {
			return false
		}
		switch inventory.Definition(item.Key).Category {
		case assets.Important:
			if item.Quantity != 1 {
				return false
			}
		case assets.Material, assets.Food:
		default:
			return false
		}
		seen[item.Key] = true
	}
	return true
}

func checkQuestStepItems(ctx context.Context, writer assets.Writer, items []QuestStepItem) error {
	for _, item := range items {
		quantity, err := writer.StockQuantity(ctx, item.Key)
		if err != nil {
			return err
		}
		if quantity < item.Quantity {
			return errQuestItemsMissing
		}
	}
	return nil
}

func applyQuestStepItems(ctx context.Context, writer assets.Writer, quest string, attempt int64, step QuestStep) error {
	if err := checkQuestStepItems(ctx, writer, step.RequiredItems); err != nil {
		return err
	}
	for _, item := range step.RequiredItems {
		if !item.Consume {
			continue
		}
		key := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s/%d/%s/%s", quest, attempt, step.Key, item.Key)))
		spent, err := writer.Spend(ctx, assets.GoldCurrency, "quest-stock", key, nil, assets.ItemStack{Key: item.Key, Quantity: item.Quantity})
		if err != nil {
			return err
		}
		if !spent {
			return postgres.ErrConflict
		}
	}
	return nil
}
