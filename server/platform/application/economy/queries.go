// Package economy provides character-owned asset queries and lock ordering
// for use cases spanning balances, accounts, and character records.
package economy

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type Queries struct{ db *sql.DB }

func NewQueries(db *sql.DB) (*Queries, error) {
	if db == nil {
		return nil, errors.New("asset queries require a database")
	}
	return &Queries{db: db}, nil
}

type WalletAmounts = assets.WalletAmounts
type ItemStack = assets.ItemStack

type Inventory struct {
	Currencies assets.WalletBalances `json:"currencies"`
	Items      []ItemStack           `json:"items"`
	Shared     bool                  `json:"shared,omitempty"`
}

type Reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type RewardReceipt struct {
	ResultID string    `json:"result_id"`
	Mode     string    `json:"mode"`
	Gold     int64     `json:"gold"`
	Item     ItemStack `json:"item"`
	At       time.Time `json:"at"`
}

func (s *Queries) Inventory(ctx context.Context, account, character string) (Inventory, error) {
	// A consistent snapshot keeps wallet and item balances in the same trade revision.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Inventory{}, err
	}
	defer tx.Rollback()
	var owner string
	err = tx.QueryRowContext(ctx, `SELECT a.id FROM accounts a JOIN characters c ON c.account_id = a.id
		WHERE a.id = $1 AND c.id = $2 AND a.deletion_requested_at IS NULL`, account, character).Scan(&owner)
	if postgres.IsMissing(err) {
		return Inventory{}, postgres.ErrNotFound
	}
	if err != nil {
		return Inventory{}, err
	}
	bag, err := ReadInventory(ctx, tx, character)
	if err != nil {
		return Inventory{}, err
	}
	return bag, tx.Commit()
}

func ReadInventory(ctx context.Context, query Reader, character string) (Inventory, error) {
	owner, shared, err := assets.InventoryOwner(ctx, query, character)
	if err != nil {
		return Inventory{}, err
	}
	currencies, err := assets.ReadWallet(ctx, query, owner)
	if err != nil {
		return Inventory{}, err
	}
	items, err := assets.ReadItems(ctx, query, owner)
	if err != nil {
		return Inventory{}, err
	}
	return Inventory{Currencies: currencies, Items: items, Shared: shared}, nil
}

func (s *Queries) RewardReceipts(ctx context.Context, account, character string) ([]RewardReceipt, error) {
	if err := RequireCharacterOwner(ctx, s.db, account, character); err != nil {
		return nil, err
	}
	return ReadRewardReceipts(ctx, s.db, character)
}

func ReadRewardReceipts(ctx context.Context, query Reader, character string) ([]RewardReceipt, error) {
	rows, err := query.QueryContext(ctx, `SELECT b.id, b.mode_key, r.gold, r.item_key, r.quantity, b.committed_at
		FROM room_reward_receipts r JOIN room_reward_results b ON r.result_id = b.id WHERE character_id = $1
		ORDER BY b.committed_at DESC, b.id DESC LIMIT 50`, character)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]RewardReceipt, 0)
	for rows.Next() {
		var reward RewardReceipt
		if err := rows.Scan(&reward.ResultID, &reward.Mode, &reward.Gold, &reward.Item.Key, &reward.Item.Quantity, &reward.At); err != nil {
			return nil, err
		}
		result = append(result, reward)
	}
	return result, rows.Err()
}

func RequireCharacterOwner(ctx context.Context, db Reader, account, character string) error {
	var id string
	err := db.QueryRowContext(ctx, `SELECT id FROM characters WHERE account_id = $1 AND id = $2`, account, character).Scan(&id)
	if postgres.IsMissing(err) {
		return postgres.ErrNotFound
	}
	return err
}
