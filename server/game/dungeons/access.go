package dungeons

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func Unlocked(ctx context.Context, db rowReader, account, activity string) (bool, error) {
	var unlocked bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dungeon_unlocks WHERE account_id=$1 AND activity_key=$2)`,
		account, activity).Scan(&unlocked)
	return unlocked, err
}

// UnlockTx charges for a new unlock once, in the caller's admission transaction.
func UnlockTx(ctx context.Context, tx *sql.Tx, account, character, activity string, cost *Assets) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO dungeon_unlocks(account_id,activity_key)
		VALUES ($1,$2) ON CONFLICT DO NOTHING`, account, activity)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if rows == 0 || err != nil || cost == nil {
		return err
	}
	writer, err := assets.LockOwnedActiveCharacterTx(ctx, tx, account, character)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(account+"/"+activity)))
	spent, err := writer.Spend(ctx, assets.GoldCurrency, "dungeon-unlock", key, cost.Currencies, cost.Item)
	if err == nil && !spent {
		return ErrRewardCost
	}
	return err
}

func ClaimCount(ctx context.Context, db rowReader, account, activity, period string) (uint32, error) {
	var used uint32
	err := db.QueryRowContext(ctx, `SELECT claims FROM dungeon_reward_usage WHERE account_id=$1 AND activity_key=$2 AND period=$3`,
		account, activity, period).Scan(&used)
	if postgres.IsMissing(err) {
		return 0, nil
	}
	return used, err
}
