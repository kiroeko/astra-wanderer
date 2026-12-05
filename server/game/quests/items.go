package quests

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type StepItem struct {
	Key      string `json:"key"`
	Quantity int64  `json:"quantity"`
	Consume  bool   `json:"consume,omitempty"`
}

var ErrItemsMissing = &httpapi.HTTPError{Status: http.StatusConflict, Code: "quest_items_missing",
	Message: "the required items are unavailable in the account backpack"}

func validQuestStepItems(items []StepItem, inventory assets.InventoryRules) bool {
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

func durableDelivery(inventory assets.InventoryRules, item StepItem) bool {
	return item.Consume && inventory.Definition(item.Key).Category == assets.Important
}

func unfulfilledStepItems(ctx context.Context, tx *sql.Tx, writer assets.Writer, inventory assets.InventoryRules,
	account string, quest Definition, step Step) ([]StepItem, error) {
	var pending []StepItem
	for _, item := range step.RequiredItems {
		if inventory.Definition(item.Key).Category == assets.Important {
			steps := []string{step.Key}
			if !item.Consume {
				// On replay, possession checks before the original hand-in can
				// use that delivery. A later check still requires the item.
				steps = nil
				for _, later := range quest.Steps[quest.StepIndex(step.Key)+1:] {
					steps = append(steps, later.Key)
				}
			}
			var delivered bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM player_quest_item_deliveries
				WHERE account_id=$1 AND quest_key=$2 AND step_key=ANY($3::varchar[]) AND item_key=$4)`, account, quest.Key, steps, item.Key).Scan(&delivered)
			if err != nil {
				return nil, err
			}
			if delivered {
				continue
			}
		}
		quantity, err := writer.StockQuantity(ctx, item.Key)
		if err != nil {
			return nil, err
		}
		if quantity < item.Quantity {
			return nil, ErrItemsMissing
		}
		pending = append(pending, item)
	}
	return pending, nil
}

func CheckStepItems(ctx context.Context, tx *sql.Tx, writer assets.Writer, inventory assets.InventoryRules, account string, quest Definition, step Step) error {
	_, err := unfulfilledStepItems(ctx, tx, writer, inventory, account, quest, step)
	return err
}

func ApplyStepItems(ctx context.Context, tx *sql.Tx, writer assets.Writer, inventory assets.InventoryRules,
	account string, quest Definition, attempt int64, step Step) error {
	pending, err := unfulfilledStepItems(ctx, tx, writer, inventory, account, quest, step)
	if err != nil {
		return err
	}
	for _, item := range pending {
		if !item.Consume {
			continue
		}
		key := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s/%d/%s/%s", quest.Key, attempt, step.Key, item.Key)))
		spent, err := writer.Spend(ctx, assets.GoldCurrency, "quest-stock", key, nil, assets.ItemStack{Key: item.Key, Quantity: item.Quantity})
		if err != nil {
			return err
		}
		if !spent {
			return postgres.ErrConflict
		}
		if durableDelivery(inventory, item) {
			if err := recordItemDeliveryTx(ctx, tx, account, ItemDelivery{Quest: quest.Key, Step: step.Key, Item: item.Key}); err != nil {
				return err
			}
		}
	}
	return nil
}
