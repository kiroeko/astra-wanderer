package results

import (
	"bytes"
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type RewardResultKey struct {
	ID, Room, Mode string
	Epoch, Tick    uint64
}

func registerReward(ctx context.Context, tx *sql.Tx, key RewardResultKey, digest [32]byte) (bool, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO room_reward_results (id, room_id, room_epoch, tick, mode_key, digest)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (id) DO NOTHING`, key.ID, key.Room, key.Epoch, key.Tick, key.Mode, digest[:])
	if err != nil {
		return false, err
	}
	inserted, err := result.RowsAffected()
	return inserted != 0, err
}

func readRewardStatus(ctx context.Context, tx *sql.Tx, id string, digest [32]byte) (bool, error) {
	return scanRewardStatus(tx.QueryRowContext(ctx, `SELECT digest, committed_at IS NOT NULL FROM room_reward_results WHERE id = $1`, id), digest)
}

func scanRewardStatus(row *sql.Row, digest [32]byte) (bool, error) {
	var previous []byte
	var committed bool
	err := row.Scan(&previous, &committed)
	if err == nil && !bytes.Equal(previous, digest[:]) {
		err = postgres.ErrConflict
	}
	return committed, err
}

type RewardRecipient struct {
	Character, Item string
	Gold, Quantity  int64
}

// SettleRewardTx reserves and locks the result ahead of any recipient writes.
// The use case applies its effects in this transaction. The result is only
// committed alongside every recipient receipt.
func SettleRewardTx(ctx context.Context, tx *sql.Tx, key RewardResultKey, digest [32]byte,
	deliver func(staged bool) ([]RewardRecipient, error)) error {
	inserted, err := registerReward(ctx, tx, key, digest)
	if err != nil {
		return err
	}
	committed, err := scanRewardStatus(tx.QueryRowContext(ctx,
		`SELECT digest, committed_at IS NOT NULL FROM room_reward_results WHERE id = $1 FOR UPDATE`, key.ID), digest)
	if err != nil || committed {
		return err
	}
	recipients, err := deliver(!inserted)
	if err != nil {
		return err
	}
	for _, recipient := range recipients {
		if _, err := tx.ExecContext(ctx, `INSERT INTO room_reward_receipts (result_id, character_id, gold, item_key, quantity)
			VALUES ($1, $2, $3, $4, $5)`, key.ID, recipient.Character, recipient.Gold, recipient.Item, recipient.Quantity); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE room_reward_results SET committed_at = statement_timestamp() WHERE id = $1`, key.ID)
	return err
}
