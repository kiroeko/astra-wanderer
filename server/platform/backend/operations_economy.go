package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

type AssetChange struct {
	ID         uint64    `json:"id,string"`
	Source     string    `json:"source"`
	ReceiptID  string    `json:"receipt_id"`
	GoldDelta  int64     `json:"gold_delta"`
	Item       ItemStack `json:"item"`
	RequestKey string    `json:"request_key,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	At         time.Time `json:"at"`
}

func RecordAssets(ctx context.Context, tx *sql.Tx, character, source, receipt string, gold int64, item ItemStack) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO asset_ledger (character_id, source, receipt_id, gold_delta, item_key, item_delta)
		VALUES (?, ?, ?, ?, ?, ?)`, character, source, receipt, gold, item.Key, item.Quantity)
	return err
}

func assetHistory(ctx context.Context, query economyReader, character string, before uint64) ([]AssetChange, error) {
	rows, err := query.QueryContext(ctx, `SELECT l.id, l.source, l.receipt_id, l.gold_delta, l.item_key, l.item_delta,
		COALESCE(g.request_key, ''), COALESCE(g.reason, ''), l.created_at
		FROM asset_ledger l LEFT JOIN operator_grants g ON l.source = 'grant' AND g.id = l.receipt_id
		WHERE l.character_id = ? AND (? = 0 OR l.id < ?) ORDER BY l.id DESC LIMIT 50`, character, before, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]AssetChange, 0)
	for rows.Next() {
		var change AssetChange
		if err := rows.Scan(&change.ID, &change.Source, &change.ReceiptID, &change.GoldDelta, &change.Item.Key,
			&change.Item.Quantity, &change.RequestKey, &change.Reason, &change.At); err != nil {
			return nil, err
		}
		items = append(items, change)
	}
	return items, rows.Err()
}

type AssetGrant struct {
	Gold   int64     `json:"gold"`
	Item   ItemStack `json:"item"`
	Reason string    `json:"reason"`
}

type GrantReceipt struct {
	ID          string `json:"id"`
	CharacterID string `json:"character_id"`
	OperatorID  string `json:"operator_id"`
	RequestKey  string `json:"request_key"`
	AssetGrant
	At time.Time `json:"at"`
}

func (grant AssetGrant) valid() bool {
	return grant.Gold >= 0 && grant.Gold <= 1_000_000 && grant.Item.Quantity >= 0 && grant.Item.Quantity <= 1_000_000 &&
		(grant.Gold > 0 || grant.Item.Quantity > 0) && len(grant.Reason) > 0 && len(grant.Reason) <= 512 &&
		(grant.Item.Quantity == 0 && grant.Item.Key == "" || grant.Item.Quantity > 0 && ValidKey(grant.Item.Key, 64))
}

const grantColumns = "id, character_id, operator_id, request_key, gold, item_key, quantity, reason, created_at"

func scanGrant(row rowScanner) (GrantReceipt, error) {
	var result GrantReceipt
	err := row.Scan(&result.ID, &result.CharacterID, &result.OperatorID, &result.RequestKey,
		&result.Gold, &result.Item.Key, &result.Item.Quantity, &result.Reason, &result.At)
	return result, err
}

func (s *Store) grantAssets(ctx context.Context, actor Identity, character, request string, input AssetGrant) (GrantReceipt, error) {
	input.Reason = strings.TrimSpace(input.Reason)
	if !ValidKey(character, 64) || !ValidKey(request, 64) || !input.valid() {
		return GrantReceipt{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (GrantReceipt, error) {
		if err := requireGrantAdmin(ctx, tx, actor.ID); err != nil {
			return GrantReceipt{}, err
		}
		owners, err := lockEconomyCharacters(ctx, tx, []string{character}, actor.ID)
		if err != nil {
			return GrantReceipt{}, err
		}
		// Recheck after locking the actor's account so revocation cannot race the grant.
		if err := requireGrantAdmin(ctx, tx, actor.ID); err != nil {
			return GrantReceipt{}, err
		}
		previous, err := scanGrant(tx.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM operator_grants
			WHERE character_id = ? AND request_key = ?`, character, request))
		if err == nil {
			if previous.AssetGrant != input {
				return GrantReceipt{}, ErrConflict
			}
			return previous, nil
		}
		if !IsMissing(err) {
			return GrantReceipt{}, err
		}
		return applyGrant(ctx, tx, actor.ID, owners[character], character, request, input)
	})
}

func requireGrantAdmin(ctx context.Context, tx *sql.Tx, account string) error {
	var admin string
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = ? AND role = 'admin'
		AND (banned_until IS NULL OR banned_until <= UTC_TIMESTAMP(6))`, account).Scan(&admin)
	if IsMissing(err) {
		return ErrForbidden
	}
	return err
}

func applyGrant(ctx context.Context, tx *sql.Tx, admin, recipient, character, request string, input AssetGrant) (GrantReceipt, error) {
	id := rand.Text()
	_, err := tx.ExecContext(ctx, `INSERT INTO operator_grants (id, character_id, operator_id, request_key, gold, item_key, quantity, reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, character, admin, request, input.Gold, input.Item.Key, input.Item.Quantity, input.Reason)
	if err != nil {
		return GrantReceipt{}, err
	}
	if err := addGold(ctx, tx, character, input.Gold); err != nil {
		return GrantReceipt{}, err
	}
	if input.Item.Quantity > 0 {
		if err := AddItem(ctx, tx, character, input.Item); err != nil {
			return GrantReceipt{}, err
		}
	}
	if err := RecordAssets(ctx, tx, character, "grant", id, input.Gold, input.Item); err != nil {
		return GrantReceipt{}, err
	}
	receipt, err := scanGrant(tx.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM operator_grants WHERE id = ?`, id))
	if err != nil {
		return GrantReceipt{}, err
	}
	details, err := json.Marshal(receipt)
	if err != nil {
		return GrantReceipt{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
		VALUES (?, 'grant_assets', ?, 'success', ?, UTC_TIMESTAMP(6))`, admin, character, details)
	if err != nil {
		return GrantReceipt{}, err
	}
	err = notify(ctx, tx, recipient, "grant/"+id, "asset_grant", map[string]any{
		"character_id": character, "receipt_id": id, "gold": input.Gold, "item": input.Item, "reason": input.Reason,
	})
	return receipt, err
}
