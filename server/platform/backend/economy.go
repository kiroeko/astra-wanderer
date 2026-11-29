package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type Payout struct {
	Gold int64     `json:"gold"`
	Item ItemStack `json:"item"`
}

func (p Payout) Validate() error {
	if p.Gold < 0 || p.Gold > 1_000_000 || p.Item.Quantity < 0 || p.Item.Quantity > 1_000_000 ||
		p.Item.Quantity == 0 && (p.Item.Key != "" || p.Gold == 0) || p.Item.Quantity > 0 && !ValidKey(p.Item.Key, 64) {
		return ErrInvalid
	}
	return nil
}

type Inventory struct {
	Currencies WalletAmounts `json:"currencies"`
	Items      []ItemStack   `json:"items"`
}

type economyReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// RoomReward describes one game-defined payout to its recipients. ID identifies
// the same intent across retries. Source labels the asset ledger; an empty
// NotificationKind suppresses inbox delivery. CountWin opts into ranking,
// which commits separately from asset delivery.
type RoomReward struct {
	ID               string    `json:"id"`
	Source           string    `json:"source"`
	NotificationKind string    `json:"notification_kind,omitempty"`
	CountWin         bool      `json:"count_win"`
	Room             string    `json:"room"`
	Epoch            uint64    `json:"epoch"`
	Tick             uint64    `json:"tick"`
	Mode             string    `json:"mode"`
	Characters       []string  `json:"characters"`
	Gold             int64     `json:"gold"`
	Item             ItemStack `json:"item"`
	OccurredAt       time.Time `json:"occurred_at"`
}

type RewardReceipt struct {
	ResultID string    `json:"result_id"`
	Mode     string    `json:"mode"`
	Gold     int64     `json:"gold"`
	Item     ItemStack `json:"item"`
	At       time.Time `json:"at"`
}

func (result RoomReward) normalized() (RoomReward, error) {
	result.OccurredAt = result.OccurredAt.UTC().Truncate(time.Microsecond)
	result.Characters = slices.Clone(result.Characters)
	slices.Sort(result.Characters)
	// The longest notification key is "reward/" + ID + "/" + a 64-byte character key.
	if !ValidKey(result.ID, 118) || strings.HasPrefix(result.ID, tournamentRewardPrefix) || !ValidKey(result.Source, 16) ||
		result.NotificationKind != "" && !ValidKey(result.NotificationKind, 32) ||
		!ValidKey(result.Room, 64) || !ValidKey(result.Mode, 64) || result.Epoch == 0 || result.Tick == 0 || result.OccurredAt.IsZero() ||
		len(result.Characters) == 0 || len(result.Characters) > 64 || (Payout{Gold: result.Gold, Item: result.Item}).Validate() != nil {
		return RoomReward{}, ErrInvalid
	}
	for index, id := range result.Characters {
		if !ValidKey(id, 64) || index > 0 && id == result.Characters[index-1] {
			return RoomReward{}, ErrInvalid
		}
	}
	return result, nil
}

func (s *Store) ApplyRoomReward(ctx context.Context, result RoomReward) error {
	result, err := result.normalized()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	if result.CountWin {
		if err := s.recordRoomResultScores(ctx, result, digest); err != nil {
			return err
		}
	}
	return s.deliverRoomResultAssets(ctx, result, digest)
}

func (s *Store) recordRoomResultScores(ctx context.Context, result RoomReward, digest [32]byte) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		scored, _, err := lockRoomRewardResult(ctx, tx, result, digest)
		if err != nil || scored {
			return struct{}{}, err
		}
		targets, err := tournaments.LockWinTargetsTx(ctx, tx, result.Mode, result.OccurredAt)
		if err != nil {
			return struct{}{}, err
		}
		season, err := seasons.ActiveID(ctx, tx, result.Mode, result.OccurredAt)
		if err != nil {
			return struct{}{}, err
		}
		recipients, _, err := lockRoomRewardRecipients(ctx, tx, result.Characters)
		if err != nil {
			return struct{}{}, err
		}
		for _, id := range recipients {
			if err := addRankedWin(ctx, tx, result.Mode, season, id); err != nil {
				return struct{}{}, err
			}
			for _, target := range targets {
				if err := target.ApplyWinTx(ctx, tx, id, result.OccurredAt); err != nil {
					return struct{}{}, err
				}
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE room_reward_results SET score_committed_at = statement_timestamp() WHERE id = $1`, result.ID)
		return struct{}{}, err
	})
	return err
}

func (s *Store) deliverRoomResultAssets(ctx context.Context, result RoomReward, digest [32]byte) error {
	key := result.ID
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		_, paid, err := lockRoomRewardResult(ctx, tx, result, digest)
		if err != nil || paid {
			return struct{}{}, err
		}
		recipients, owners, err := lockRoomRewardRecipients(ctx, tx, result.Characters)
		if err != nil {
			return struct{}{}, err
		}
		for _, id := range recipients {
			if result.Item.Quantity > 0 {
				if err := AddItem(ctx, tx, id, result.Item); err != nil {
					return struct{}{}, rewardItemError(err)
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO room_reward_receipts (result_id, character_id, gold, item_key, quantity)
				VALUES ($1, $2, $3, $4, $5)`, key, id, result.Gold, result.Item.Key, result.Item.Quantity); err != nil {
				return struct{}{}, err
			}
			if _, err := applyWalletAndRecord(ctx, tx, id, result.Source, key, goldWalletDelta(result.Gold), result.Item); err != nil {
				return struct{}{}, rewardWalletError(err)
			}
			if result.NotificationKind == "" {
				continue
			}
			if err := inbox.NotifyTx(ctx, tx, owners[id], "reward/"+key+"/"+id, result.NotificationKind,
				map[string]any{"character_id": id, "result_id": key, "gold": result.Gold, "item": result.Item}); err != nil {
				return struct{}{}, err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE room_reward_results SET committed_at = statement_timestamp() WHERE id = $1`, key)
		return struct{}{}, err
	})
	return err
}

func rewardWalletError(err error) error {
	if errors.Is(err, ErrConflict) {
		return fmt.Errorf("%w: %w", errRewardAssetCapacity, err)
	}
	return err
}

func rewardItemError(err error) error {
	if SQLState(err) == "23514" {
		return fmt.Errorf("%w: %w", errRewardAssetCapacity, err)
	}
	return err
}

func lockRoomRewardResult(ctx context.Context, tx *sql.Tx, result RoomReward, digest [32]byte) (scored, paid bool, err error) {
	// Fence both phases against a different payload reusing the same result ID.
	if err := registerRoomRewardResult(ctx, tx, result, digest); err != nil {
		return false, false, err
	}
	var previous []byte
	err = tx.QueryRowContext(ctx, `SELECT digest, score_committed_at IS NOT NULL, committed_at IS NOT NULL
		FROM room_reward_results WHERE id = $1 FOR UPDATE`, result.ID).Scan(&previous, &scored, &paid)
	if err == nil && !bytes.Equal(previous, digest[:]) {
		err = ErrConflict
	}
	return scored, paid, err
}

func registerRoomRewardResult(ctx context.Context, tx *sql.Tx, result RoomReward, digest [32]byte) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO room_reward_results (id, room_id, room_epoch, tick, mode_key, digest)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (id) DO NOTHING`,
		result.ID, result.Room, result.Epoch, result.Tick, result.Mode, digest[:])
	return err
}

func lockRoomRewardRecipients(ctx context.Context, tx *sql.Tx, characters []string) ([]string, map[string]string, error) {
	recipients, owners, err := roomRewardRecipients(ctx, tx, characters)
	if err != nil {
		return nil, nil, err
	}
	if err := lockEconomyAccounts(ctx, tx, owners, nil, nil); err != nil {
		return nil, nil, err
	}
	return recipients, owners, lockCharacters(ctx, tx, recipients)
}

// A durable result keeps its original digest even if an account was removed
// before delivery. Unknown character IDs still fail the whole transaction.
func roomRewardRecipients(ctx context.Context, tx *sql.Tx, ids []string) ([]string, map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT recipient.id, c.account_id, d.id IS NOT NULL
		FROM unnest($1::varchar[]) WITH ORDINALITY AS recipient(id, ord)
		LEFT JOIN characters c ON c.id = recipient.id
		LEFT JOIN deleted_characters d ON d.id = recipient.id ORDER BY recipient.ord`, ids)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	recipients := make([]string, 0, len(ids))
	owners := make(map[string]string, len(ids))
	for rows.Next() {
		var id string
		var owner sql.NullString
		var deleted bool
		if err := rows.Scan(&id, &owner, &deleted); err != nil {
			return nil, nil, err
		}
		if deleted {
			continue
		}
		if !owner.Valid {
			return nil, nil, ErrNotFound
		}
		recipients = append(recipients, id)
		owners[id] = owner.String
	}
	return recipients, owners, rows.Err()
}

func (s *Store) Inventory(ctx context.Context, account, character string) (Inventory, error) {
	// A consistent snapshot keeps wallet and item balances in the same trade revision.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Inventory{}, err
	}
	defer tx.Rollback()
	var owner string
	err = tx.QueryRowContext(ctx, `SELECT a.id FROM accounts a JOIN characters c ON c.account_id = a.id
		WHERE a.id = $1 AND c.id = $2 AND a.deletion_requested_at IS NULL`, account, character).Scan(&owner)
	if IsMissing(err) {
		return Inventory{}, ErrNotFound
	}
	if err != nil {
		return Inventory{}, err
	}
	bag, err := readInventory(ctx, tx, character)
	if err != nil {
		return Inventory{}, err
	}
	return bag, tx.Commit()
}

func readInventory(ctx context.Context, query economyReader, character string) (Inventory, error) {
	currencies, err := assets.ReadWallet(ctx, query, character)
	if err != nil {
		return Inventory{}, err
	}
	bag := Inventory{Currencies: currencies, Items: make([]ItemStack, 0)}
	rows, err := query.QueryContext(ctx, `SELECT item_key, quantity FROM item_stacks WHERE character_id = $1 AND quantity > 0 ORDER BY item_key`, character)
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

func (s *Store) RewardReceipts(ctx context.Context, account, character string) ([]RewardReceipt, error) {
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return nil, err
	}
	return readRewardReceipts(ctx, s.db, character)
}

func readRewardReceipts(ctx context.Context, query economyReader, character string) ([]RewardReceipt, error) {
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

func (s *Store) ownsCharacter(ctx context.Context, account, character string) error {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM characters WHERE account_id = $1 AND id = $2`, account, character).Scan(&id)
	if IsMissing(err) {
		return ErrNotFound
	}
	return err
}

// Character ownership is fixed at creation. Resolve owners before taking any
// economy locks so account references are always locked ahead of characters.
func characterOwners(ctx context.Context, tx *sql.Tx, ids []string) (map[string]string, error) {
	owners := make(map[string]string, len(ids))
	for _, id := range ids {
		var owner string
		if err := tx.QueryRowContext(ctx, `SELECT account_id FROM characters WHERE id = $1`, id).Scan(&owner); err != nil {
			if IsMissing(err) {
				return nil, ErrNotFound
			}
			return nil, err
		}
		owners[id] = owner
	}
	return owners, nil
}

// Explicitly take the account share locks that notification or purchase foreign
// keys would otherwise acquire after the character locks. Profile changes and
// storage creates request exclusive locks in the same account ID order.
func lockEconomyAccounts(ctx context.Context, tx *sql.Tx, owners map[string]string, shared, exclusive []string) error {
	writeLock := make(map[string]bool, len(owners)+len(shared)+len(exclusive))
	for _, account := range owners {
		writeLock[account] = false
	}
	for _, account := range shared {
		writeLock[account] = false
	}
	for _, account := range exclusive {
		writeLock[account] = true
	}
	for _, account := range slices.Sorted(maps.Keys(writeLock)) {
		if writeLock[account] {
			if err := lockAccounts(ctx, tx, account); err != nil {
				return err
			}
			continue
		}
		var locked string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 FOR SHARE`, account).Scan(&locked); err != nil {
			if IsMissing(err) {
				return ErrNotFound
			}
			return err
		}
	}
	return nil
}

func lockEconomyCharacters(ctx context.Context, tx *sql.Tx, ids []string, relatedAccounts ...string) (map[string]string, error) {
	owners, err := characterOwners(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	if err := lockEconomyAccounts(ctx, tx, owners, relatedAccounts, nil); err != nil {
		return nil, err
	}
	return owners, lockCharacters(ctx, tx, ids)
}

// Every economy transaction locks participating characters in ID order before
// changing any wallet or item. This also covers creating the first balance row.
func lockCharacters(ctx context.Context, tx *sql.Tx, ids []string) error {
	for _, id := range ids {
		var locked string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM characters WHERE id = $1 FOR UPDATE`, id).Scan(&locked); err != nil {
			if IsMissing(err) {
				return ErrNotFound
			}
			return err
		}
	}
	return nil
}

// LockCharacterAssets serializes a game payout with other asset changes.
// Call it before writing a balance or its ledger in the same transaction.
func LockCharacterAssets(ctx context.Context, tx *sql.Tx, character string) error {
	return lockCharacters(ctx, tx, []string{character})
}

func AddItem(ctx context.Context, tx *sql.Tx, id string, item ItemStack) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO item_stacks (character_id, item_key, quantity) VALUES ($1, $2, $3)
		ON CONFLICT (character_id, item_key) DO UPDATE SET quantity = item_stacks.quantity + EXCLUDED.quantity`, id, item.Key, item.Quantity)
	return err
}
