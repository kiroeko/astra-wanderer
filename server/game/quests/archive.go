package quests

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type ItemDelivery struct {
	Quest string `json:"quest"`
	Step  string `json:"step"`
	Item  string `json:"item"`
}

func ReadItemDeliveries(ctx context.Context, db RowsReader, account string) ([]ItemDelivery, error) {
	rows, err := db.QueryContext(ctx, `SELECT quest_key,step_key,item_key FROM player_quest_item_deliveries
		WHERE account_id=$1 ORDER BY quest_key,step_key,item_key`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var deliveries []ItemDelivery
	for rows.Next() {
		var delivery ItemDelivery
		if err := rows.Scan(&delivery.Quest, &delivery.Step, &delivery.Item); err != nil {
			return nil, err
		}
		deliveries = append(deliveries, delivery)
	}
	return deliveries, rows.Err()
}

func ValidItemDeliveries(catalog Catalog, inventory assets.InventoryRules, deliveries []ItemDelivery) bool {
	seen := make(map[ItemDelivery]bool, len(deliveries))
	for _, delivery := range deliveries {
		quest, found := catalog.Find(delivery.Quest)
		index := quest.StepIndex(delivery.Step)
		if !found || index < 0 || seen[delivery] || !slices.ContainsFunc(quest.Steps[index].RequiredItems, func(item StepItem) bool {
			return item.Key == delivery.Item && durableDelivery(inventory, item)
		}) {
			return false
		}
		seen[delivery] = true
	}
	return true
}

func recordItemDeliveryTx(ctx context.Context, tx *sql.Tx, account string, delivery ItemDelivery) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_quest_item_deliveries (account_id,quest_key,step_key,item_key)
		VALUES ($1,$2,$3,$4)`, account, delivery.Quest, delivery.Step, delivery.Item)
	return err
}

func ImportTx(ctx context.Context, tx *sql.Tx, catalog Catalog, account, activeWorld string, cursors []Cursor,
	deliveries []ItemDelivery, worlds, characters map[string]string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_quests WHERE account_id=$1`, account); err != nil {
		return err
	}
	for _, cursor := range cursors {
		var receipt []byte
		if cursor.RewardReceipt != nil {
			if claimed := cursor.RewardReceipt.Character; claimed != nil {
				reward := *cursor.RewardReceipt
				character := *claimed
				character.CharacterID = characters[character.CharacterID]
				if character.CharacterID == "" {
					return postgres.ErrInvalid
				}
				reward.Character = &character
				cursor.RewardReceipt = &reward
			}
			var err error
			receipt, err = json.Marshal(cursor.RewardReceipt)
			if err != nil {
				return err
			}
		}
		var origin []byte
		if cursor.Origin != nil {
			var err error
			origin, err = json.Marshal(cursor.Origin)
			if err != nil {
				return err
			}
		}
		var attempt int64
		var since time.Time
		if err := tx.QueryRowContext(ctx, `INSERT INTO player_quests (account_id,quest_key,step_key,entered,completed,playing,objective_count,world_id,entry_authorized,reward_receipt,origin)
			VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,$10::jsonb,$11::jsonb) RETURNING attempt,step_since`, account, cursor.Key, cursor.Step, cursor.Entered,
			cursor.Completed, cursor.Playing, cursor.Count, worlds[cursor.Key], cursor.EntryAuthorized, receipt, origin).Scan(&attempt, &since); err != nil {
			return err
		}
		if cursor.Entered {
			if err := openParticipation(ctx, tx, attempt, worlds[cursor.Key], since); err != nil {
				return err
			}
		}
		if quest, _ := catalog.Find(cursor.Key); cursor.Entered && quest.Kind == "main" {
			if err := OpenMainRunTx(ctx, tx, account, quest.Key, activeWorld); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_quest_item_deliveries WHERE account_id=$1`, account); err != nil {
		return err
	}
	for _, delivery := range deliveries {
		if err := recordItemDeliveryTx(ctx, tx, account, delivery); err != nil {
			return err
		}
	}
	return nil
}
