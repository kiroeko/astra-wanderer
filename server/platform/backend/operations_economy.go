package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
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

// RecordItemChange writes the ledger for an item-only change. The game owns
// the item mutation and calls this inside that same transaction.
func RecordItemChange(ctx context.Context, tx *sql.Tx, character, source, receipt string, item ItemStack) error {
	return recordAssetChange(ctx, tx, character, source, receipt, nil, item)
}

func recordAssetChange(ctx context.Context, tx *sql.Tx, character, source, receipt string, currencies WalletAmounts, item ItemStack) error {
	keys := slices.Sorted(maps.Keys(currencies))
	if len(keys) == 0 {
		_, err := tx.ExecContext(ctx, `INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
			VALUES ($1, $2, $3, 0, $4, $5)`, character, source, receipt, item.Key, item.Quantity)
		return err
	}
	deltas := make([]int64, 0, len(keys))
	for _, key := range keys {
		deltas = append(deltas, currencies[key])
	}
	_, err := tx.ExecContext(ctx, `WITH event AS (
		INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id
	) INSERT INTO asset_ledger_wallet_deltas (ledger_id, currency_key, delta)
	SELECT event.id, line.currency_key, line.delta FROM event
	CROSS JOIN unnest($7::varchar[], $8::bigint[]) AS line(currency_key, delta)`,
		character, source, receipt, len(keys), item.Key, item.Quantity, keys, deltas)
	return err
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

type AssetGrant struct {
	Currencies WalletAmounts `json:"currencies"`
	Item       ItemStack     `json:"item"`
	Reason     string        `json:"reason"`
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
	if len(grant.Currencies) > maxWalletCurrencies || grant.Item.Quantity < 0 || grant.Item.Quantity > 1_000_000 ||
		len(grant.Currencies) == 0 && grant.Item.Quantity == 0 || len(grant.Reason) == 0 || len(grant.Reason) > 512 ||
		!utf8.ValidString(grant.Reason) || strings.ContainsRune(grant.Reason, '\x00') ||
		grant.Item.Quantity == 0 && grant.Item.Key != "" || grant.Item.Quantity > 0 && !ValidKey(grant.Item.Key, 64) {
		return false
	}
	for key, amount := range grant.Currencies {
		if !validCurrencyKey(key) || amount <= 0 || amount > 1_000_000 {
			return false
		}
	}
	return true
}

const grantColumns = "id, character_id, operator_id, request_key, currency_deltas, item_key, quantity, reason, created_at"

func scanGrant(row rowScanner) (GrantReceipt, error) {
	var result GrantReceipt
	var currencies []byte
	err := row.Scan(&result.ID, &result.CharacterID, &result.OperatorID, &result.RequestKey,
		&currencies, &result.Item.Key, &result.Item.Quantity, &result.Reason, &result.At)
	if err == nil {
		err = json.Unmarshal(currencies, &result.Currencies)
	}
	return result, err
}

func (s *Store) grantAssets(ctx context.Context, actor Identity, access [32]byte, character, request string, input AssetGrant) (GrantReceipt, error) {
	input.Reason = strings.TrimSpace(input.Reason)
	if !ValidKey(character, 64) || !ValidKey(request, 64) || !input.valid() {
		return GrantReceipt{}, ErrInvalid
	}
	if input.Currencies == nil {
		input.Currencies = WalletAmounts{}
	}
	return InTx(ctx, s, func(tx *sql.Tx) (GrantReceipt, error) {
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.grant"); err != nil {
			return GrantReceipt{}, err
		}
		characters := []string{character}
		owners, err := characterOwners(ctx, tx, characters)
		if err != nil {
			return GrantReceipt{}, err
		}
		if err := lockEconomyAccounts(ctx, tx, nil, nil, []string{actor.ID, owners[character]}); err != nil {
			return GrantReceipt{}, err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, "characters.grant"); err != nil {
			return GrantReceipt{}, err
		}
		if err := lockAccessSession(ctx, tx, actor, access); err != nil {
			return GrantReceipt{}, err
		}
		if err := lockCharacters(ctx, tx, characters); err != nil {
			return GrantReceipt{}, err
		}
		previous, err := scanGrant(tx.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM operator_grants
			WHERE character_id = $1 AND request_key = $2`, character, request))
		if err == nil {
			if previous.Item != input.Item || previous.Reason != input.Reason || !maps.Equal(previous.Currencies, input.Currencies) {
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
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND role = 'admin'
		AND (banned_until IS NULL OR banned_until <= statement_timestamp())`, account).Scan(&admin)
	if IsMissing(err) {
		return ErrForbidden
	}
	return err
}

func applyGrant(ctx context.Context, tx *sql.Tx, admin, recipient, character, request string, input AssetGrant) (GrantReceipt, error) {
	id := rand.Text()
	currencies, err := json.Marshal(input.Currencies)
	if err != nil {
		return GrantReceipt{}, err
	}
	receipt, err := scanGrant(tx.QueryRowContext(ctx, `INSERT INTO operator_grants
		(id, character_id, operator_id, request_key, currency_deltas, item_key, quantity, reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+grantColumns,
		id, character, admin, request, currencies, input.Item.Key, input.Item.Quantity, input.Reason))
	if err != nil {
		return GrantReceipt{}, err
	}
	if input.Item.Quantity > 0 {
		if err := AddItem(ctx, tx, character, input.Item); err != nil {
			return GrantReceipt{}, err
		}
	}
	if _, err := applyWalletAndRecord(ctx, tx, character, "grant", id, input.Currencies, input.Item); err != nil {
		return GrantReceipt{}, err
	}
	details, err := json.Marshal(receipt)
	if err != nil {
		return GrantReceipt{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (actor_id, action, target, outcome, details, completed_at)
		VALUES ($1, 'grant_assets', $2, 'success', $3, statement_timestamp())`, admin, character, details)
	if err != nil {
		return GrantReceipt{}, err
	}
	err = notify(ctx, tx, recipient, "grant/"+id, "asset_grant", map[string]any{
		"character_id": character, "receipt_id": id, "currencies": input.Currencies, "item": input.Item, "reason": input.Reason,
	})
	return receipt, err
}
