package economy

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type LedgerDeltas map[string]int64

func (deltas LedgerDeltas) MarshalJSON() ([]byte, error) {
	result := make(map[string]string, len(deltas))
	for key, delta := range deltas {
		result[key] = strconv.FormatInt(delta, 10)
	}
	return json.Marshal(result)
}

func (deltas *LedgerDeltas) UnmarshalJSON(raw []byte) error {
	var values map[string]string
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	result := make(LedgerDeltas, len(values))
	for key, encoded := range values {
		delta, err := strconv.ParseInt(encoded, 10, 64)
		if err != nil {
			return err
		}
		result[key] = delta
	}
	*deltas = result
	return nil
}

type AssetChange struct {
	ID             uint64           `json:"id,string"`
	Source         string           `json:"source"`
	ReceiptID      string           `json:"receipt_id"`
	CurrencyDeltas LedgerDeltas     `json:"currency_deltas"`
	Item           assets.ItemStack `json:"item"`
	RequestKey     string           `json:"request_key,omitempty"`
	Reason         string           `json:"reason,omitempty"`
	At             time.Time        `json:"at"`
}

const assetChangeProjection = `l.id, l.source, l.receipt_id,
	COALESCE((SELECT jsonb_object_agg(d.currency_key, d.delta::text) FROM asset_ledger_wallet_deltas d WHERE d.ledger_id = l.id), '{}'::jsonb),
	l.item_key, l.item_delta, COALESCE(g.request_key, ''), COALESCE(g.reason, ''), l.created_at`

func scanAssetChange(row interface{ Scan(...any) error }, change *AssetChange, prefix ...any) error {
	var currencies []byte
	if err := row.Scan(append(prefix, &change.ID, &change.Source, &change.ReceiptID, &currencies, &change.Item.Key,
		&change.Item.Quantity, &change.RequestKey, &change.Reason, &change.At)...); err != nil {
		return err
	}
	return json.Unmarshal(currencies, &change.CurrencyDeltas)
}

// CharacterAssetLedger lists up to 50 committed transactions in descending ID
// order. Pass zero for the most recent page and the last returned ID to continue.
func (s *Administration) CharacterLedger(ctx context.Context, character string, before uint64) ([]AssetChange, error) {
	if !keys.Valid(character, 64) {
		return nil, postgres.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := activeCharacterOwner(ctx, tx, character); err != nil {
		return nil, err
	}
	entries, err := ReadLedger(ctx, tx, character, before)
	if err != nil {
		return nil, err
	}
	return entries, tx.Commit()
}

func activeCharacterOwner(ctx context.Context, query Reader, character string) (string, error) {
	var owner string
	err := query.QueryRowContext(ctx, `SELECT c.account_id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = $1 AND a.deletion_requested_at IS NULL`, character).Scan(&owner)
	if postgres.IsMissing(err) {
		return "", postgres.ErrNotFound
	}
	return owner, err
}

func ReadLedger(ctx context.Context, query Reader, character string, before uint64) ([]AssetChange, error) {
	owner, _, err := assets.InventoryOwner(ctx, query, character)
	if err != nil {
		return nil, err
	}
	if before > math.MaxInt64 {
		before = 0
	}
	rows, err := query.QueryContext(ctx, `SELECT `+assetChangeProjection+`
		FROM asset_ledger l LEFT JOIN operator_grants g ON l.source = 'grant' AND g.id = l.receipt_id
		WHERE l.character_id = $1 AND ($2::bigint = 0 OR l.id < $2) ORDER BY l.id DESC LIMIT 50`, owner, before)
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
