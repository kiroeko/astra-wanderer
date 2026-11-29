package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type AssetChange struct {
	ID             uint64        `json:"id,string"`
	Source         string        `json:"source"`
	ReceiptID      string        `json:"receipt_id"`
	CurrencyDeltas WalletAmounts `json:"currency_deltas"`
	Item           ItemStack     `json:"item"`
	RequestKey     string        `json:"request_key,omitempty"`
	Reason         string        `json:"reason,omitempty"`
	At             time.Time     `json:"at"`
}

const assetChangeProjection = `l.id, l.source, l.receipt_id,
	COALESCE((SELECT jsonb_object_agg(d.currency_key, d.delta) FROM asset_ledger_wallet_deltas d WHERE d.ledger_id = l.id), '{}'::jsonb),
	l.item_key, l.item_delta, COALESCE(g.request_key, ''), COALESCE(g.reason, ''), l.created_at`

func scanAssetChange(row rowScanner, change *AssetChange, prefix ...any) error {
	var currencies []byte
	if err := row.Scan(append(prefix, &change.ID, &change.Source, &change.ReceiptID, &currencies, &change.Item.Key,
		&change.Item.Quantity, &change.RequestKey, &change.Reason, &change.At)...); err != nil {
		return err
	}
	return json.Unmarshal(currencies, &change.CurrencyDeltas)
}

// CharacterAssetLedger lists up to 50 committed transactions in descending ID
// order. Pass zero for the most recent page and the last returned ID to continue.
func (s *Store) CharacterAssetLedger(ctx context.Context, character string, before uint64) ([]AssetChange, error) {
	if !ValidKey(character, 64) {
		return nil, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := activeCharacterOwner(ctx, tx, character); err != nil {
		return nil, err
	}
	entries, err := assetHistory(ctx, tx, character, before)
	if err != nil {
		return nil, err
	}
	return entries, tx.Commit()
}

func activeCharacterOwner(ctx context.Context, query rowQuery, character string) (string, error) {
	var owner string
	err := query.QueryRowContext(ctx, `SELECT c.account_id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = $1 AND a.deletion_requested_at IS NULL`, character).Scan(&owner)
	if IsMissing(err) {
		return "", ErrNotFound
	}
	return owner, err
}

func assetHistory(ctx context.Context, query economyReader, character string, before uint64) ([]AssetChange, error) {
	if before > math.MaxInt64 {
		before = 0
	}
	rows, err := query.QueryContext(ctx, `SELECT `+assetChangeProjection+`
		FROM asset_ledger l LEFT JOIN operator_grants g ON l.source = 'grant' AND g.id = l.receipt_id
		WHERE l.character_id = $1 AND ($2::bigint = 0 OR l.id < $2) ORDER BY l.id DESC LIMIT 50`, character, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]AssetChange, 0)
	for rows.Next() {
		var change AssetChange
		if err := scanAssetChange(rows, &change); err != nil {
			return nil, err
		}
		items = append(items, change)
	}
	return items, rows.Err()
}

func (s *Store) grantAssets(ctx context.Context, actor Identity, access [32]byte, character, request string, input assets.Grant) (assets.GrantReceipt, error) {
	if !ValidKey(character, 64) || !ValidKey(request, 64) {
		return assets.GrantReceipt{}, ErrInvalid
	}
	input, err := input.Normalize()
	if err != nil {
		return assets.GrantReceipt{}, assetError(err)
	}
	return InTx(ctx, s, func(tx *sql.Tx) (assets.GrantReceipt, error) {
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.grant"); err != nil {
			return assets.GrantReceipt{}, err
		}
		characters := []string{character}
		owners, err := characterOwners(ctx, tx, characters)
		if err != nil {
			return assets.GrantReceipt{}, err
		}
		if err := lockEconomyAccounts(ctx, tx, nil, nil, []string{actor.ID, owners[character]}); err != nil {
			return assets.GrantReceipt{}, err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.grant"); err != nil {
			return assets.GrantReceipt{}, err
		}
		if err := lockAccessSession(ctx, tx, actor, access); err != nil {
			return assets.GrantReceipt{}, err
		}
		if err := lockCharacters(ctx, tx, characters); err != nil {
			return assets.GrantReceipt{}, err
		}
		receipt, created, err := assets.PostGrant(ctx, tx, character, GoldCurrency, actor.ID, request, input)
		if err != nil || !created {
			return receipt, assetError(err)
		}
		return receipt, recordGrantEffects(ctx, tx, actor.ID, owners[character], receipt)
	})
}

func requireGrantAdmin(ctx context.Context, tx *sql.Tx, account string) error {
	var admin string
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND role = 'admin'
		AND (banned_until IS NULL OR banned_until <= statement_timestamp())`, account).Scan(&admin)
	if IsMissing(err) {
		return ErrForbidden
	}
	return err
}

func recordGrantEffects(ctx context.Context, tx *sql.Tx, admin, recipient string, receipt assets.GrantReceipt) error {
	details, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
		VALUES ($1, 'grant_assets', $2, 'success', $3, statement_timestamp())`, admin, receipt.CharacterID, details)
	if err != nil {
		return err
	}
	return inbox.NotifyTx(ctx, tx, recipient, "grant/"+receipt.ID, "asset_grant", map[string]any{
		"character_id": receipt.CharacterID, "receipt_id": receipt.ID, "currencies": receipt.Currencies, "item": receipt.Item, "reason": receipt.Reason,
	})
}
