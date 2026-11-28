package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

type ItemStack struct {
	Key      string `json:"key"`
	Quantity int64  `json:"quantity"`
}

type VictoryPayout struct {
	Gold int64     `json:"gold"`
	Item ItemStack `json:"item"`
}

func (p VictoryPayout) Validate() error {
	if p.Gold < 0 || p.Gold > 1_000_000 || p.Item.Quantity < 0 || p.Item.Quantity > 1_000_000 ||
		p.Item.Quantity == 0 && (p.Item.Key != "" || p.Gold == 0) || p.Item.Quantity > 0 && !validKey(p.Item.Key, 64) {
		return ErrInvalid
	}
	return nil
}

type Inventory struct {
	Gold  int64       `json:"gold"`
	Items []ItemStack `json:"items"`
}

type economyReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type Victory struct {
	Room       string
	Epoch      uint64
	Tick       uint64
	Mode       string
	Characters []string
	Gold       int64
	Item       ItemStack
	OccurredAt time.Time
}

type BattleReward struct {
	ResultID string    `json:"result_id"`
	Mode     string    `json:"mode"`
	Gold     int64     `json:"gold"`
	Item     ItemStack `json:"item"`
	At       time.Time `json:"at"`
}

func (result Victory) normalized() (Victory, error) {
	result.OccurredAt = result.OccurredAt.UTC().Truncate(time.Microsecond)
	result.Characters = slices.Clone(result.Characters)
	slices.Sort(result.Characters)
	if !validKey(result.Room, 64) || !validKey(result.Mode, 64) || result.Epoch == 0 || result.Tick == 0 || result.OccurredAt.IsZero() ||
		len(result.Characters) == 0 || len(result.Characters) > 64 || (VictoryPayout{Gold: result.Gold, Item: result.Item}).Validate() != nil {
		return Victory{}, ErrInvalid
	}
	for index, id := range result.Characters {
		if !validKey(id, 64) || index > 0 && id == result.Characters[index-1] {
			return Victory{}, ErrInvalid
		}
	}
	return result, nil
}

func (result Victory) key() string {
	return fmt.Sprintf("%s/%016x/%d", result.Room, result.Epoch, result.Tick)
}

func (s *Store) AwardVictory(ctx context.Context, result Victory) error {
	result, err := result.normalized()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	key := result.key()
	_, err = withTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		_, err := tx.ExecContext(ctx, `INSERT INTO battle_results (id, room_id, room_epoch, tick, mode_key, digest)
			VALUES (?, ?, ?, ?, ?, ?)`, key, result.Room, result.Epoch, result.Tick, result.Mode, digest[:])
		if errors.Is(duplicateRecord(err), ErrConflict) {
			var previous []byte
			if err := tx.QueryRowContext(ctx, `SELECT digest FROM battle_results WHERE id = ?`, key).Scan(&previous); err != nil {
				return struct{}{}, err
			}
			if !bytes.Equal(previous, digest[:]) {
				return struct{}{}, ErrConflict
			}
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		tournaments, err := eligibleTournaments(ctx, tx, result)
		if err != nil {
			return struct{}{}, err
		}
		if err := lockCharacters(ctx, tx, result.Characters); err != nil {
			return struct{}{}, err
		}
		var season string
		err = tx.QueryRowContext(ctx, `SELECT id FROM seasons WHERE mode_key = ? AND starts_at <= ? AND ends_at > ?`,
			result.Mode, result.OccurredAt, result.OccurredAt).Scan(&season)
		if err != nil && !isMissing(err) {
			return struct{}{}, err
		}
		for _, id := range result.Characters {
			if err := addGold(ctx, tx, id, result.Gold); err != nil {
				return struct{}{}, err
			}
			if result.Item.Quantity > 0 {
				if err := addItem(ctx, tx, id, result.Item); err != nil {
					return struct{}{}, err
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO battle_rewards (result_id, character_id, gold, item_key, quantity)
				VALUES (?, ?, ?, ?, ?)`, key, id, result.Gold, result.Item.Key, result.Item.Quantity); err != nil {
				return struct{}{}, err
			}
			if err := recordAssets(ctx, tx, id, "battle", key, result.Gold, result.Item); err != nil {
				return struct{}{}, err
			}
			if err := addRankedWin(ctx, tx, result.Mode, season, id); err != nil {
				return struct{}{}, err
			}
			for _, tournament := range tournaments {
				if err := tournamentWin(ctx, tx, tournament, id, result.OccurredAt); err != nil {
					return struct{}{}, err
				}
			}
			var account string
			if err := tx.QueryRowContext(ctx, `SELECT account_id FROM characters WHERE id = ?`, id).Scan(&account); err != nil {
				return struct{}{}, err
			}
			if err := notify(ctx, tx, account, "reward/"+key+"/"+id, "battle_reward",
				map[string]any{"character_id": id, "result_id": key, "gold": result.Gold, "item": result.Item}); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

func (s *Store) Inventory(ctx context.Context, account, character string) (Inventory, error) {
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return Inventory{}, err
	}
	// A consistent snapshot keeps wallet and item balances in the same trade revision.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Inventory{}, err
	}
	defer tx.Rollback()
	bag, err := readInventory(ctx, tx, character)
	if err != nil {
		return Inventory{}, err
	}
	return bag, tx.Commit()
}

func readInventory(ctx context.Context, query economyReader, character string) (Inventory, error) {
	bag := Inventory{Items: make([]ItemStack, 0)}
	err := query.QueryRowContext(ctx, `SELECT gold FROM wallets WHERE character_id = ?`, character).Scan(&bag.Gold)
	if err != nil && !isMissing(err) {
		return Inventory{}, err
	}
	rows, err := query.QueryContext(ctx, `SELECT item_key, quantity FROM item_stacks WHERE character_id = ? AND quantity > 0 ORDER BY item_key`, character)
	if err != nil {
		return Inventory{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var stack ItemStack
		if err := rows.Scan(&stack.Key, &stack.Quantity); err != nil {
			return Inventory{}, err
		}
		bag.Items = append(bag.Items, stack)
	}
	if err := rows.Err(); err != nil {
		return Inventory{}, err
	}
	return bag, nil
}

func (s *Store) BattleRewards(ctx context.Context, account, character string) ([]BattleReward, error) {
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return nil, err
	}
	return readBattleRewards(ctx, s.db, character)
}

func readBattleRewards(ctx context.Context, query economyReader, character string) ([]BattleReward, error) {
	rows, err := query.QueryContext(ctx, `SELECT b.id, b.mode_key, r.gold, r.item_key, r.quantity, b.committed_at
		FROM battle_rewards r JOIN battle_results b ON r.result_id = b.id WHERE character_id = ?
		ORDER BY b.committed_at DESC, b.id DESC LIMIT 50`, character)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]BattleReward, 0)
	for rows.Next() {
		var reward BattleReward
		if err := rows.Scan(&reward.ResultID, &reward.Mode, &reward.Gold, &reward.Item.Key, &reward.Item.Quantity, &reward.At); err != nil {
			return nil, err
		}
		result = append(result, reward)
	}
	return result, rows.Err()
}

func (s *Store) ownsCharacter(ctx context.Context, account, character string) error {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM characters WHERE account_id = ? AND id = ?`, account, character).Scan(&id)
	if isMissing(err) {
		return ErrNotFound
	}
	return err
}

// Every economy transaction locks participating characters in ID order before
// changing any wallet or item. This also covers creating the first balance row.
func lockCharacters(ctx context.Context, tx *sql.Tx, ids []string) error {
	for _, id := range ids {
		var locked string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM characters WHERE id = ? FOR UPDATE`, id).Scan(&locked); err != nil {
			if isMissing(err) {
				return ErrNotFound
			}
			return err
		}
	}
	return nil
}

func addGold(ctx context.Context, tx *sql.Tx, id string, amount int64) error {
	if amount == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO wallets (character_id, gold) VALUES (?, ?) ON DUPLICATE KEY UPDATE gold = gold + ?`,
		id, amount, amount)
	return err
}

func addItem(ctx context.Context, tx *sql.Tx, id string, item ItemStack) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO item_stacks (character_id, item_key, quantity) VALUES (?, ?, ?)
		ON DUPLICATE KEY UPDATE quantity = quantity + ?`, id, item.Key, item.Quantity, item.Quantity)
	return err
}
