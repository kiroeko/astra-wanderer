package quests

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

func ImportTx(ctx context.Context, tx *sql.Tx, catalog Catalog, account, activeWorld string, cursors []Cursor,
	worlds, characters map[string]string) error {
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
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_quests (account_id,quest_key,step_key,entered,completed,playing,objective_count,world_id,entry_authorized,reward_receipt,origin)
			VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,$10::jsonb,$11::jsonb)`, account, cursor.Key, cursor.Step, cursor.Entered,
			cursor.Completed, cursor.Playing, cursor.Count, worlds[cursor.Key], cursor.EntryAuthorized, receipt, origin); err != nil {
			return err
		}
		if quest, _ := catalog.Find(cursor.Key); cursor.Entered && quest.Kind == "main" {
			if err := OpenMainRunTx(ctx, tx, account, quest.Key, activeWorld); err != nil {
				return err
			}
		}
	}
	return nil
}
