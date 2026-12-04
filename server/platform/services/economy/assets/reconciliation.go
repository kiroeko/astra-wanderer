package assets

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

var (
	ErrReconciliationChanged     = errors.New("asset reconciliation revision changed")
	ErrReconciliationUnavailable = errors.New("the report has no repairable differences")
)

const (
	currencyAssetKind = "currency"
	itemAssetKind     = "item"
)

// ReconciliationEvidence checks receipts owned by the caller's domains
// against the ledger in the same PostgreSQL snapshot.
type ReconciliationEvidence func(context.Context, *sql.Tx, string) ([]string, error)

type ReconciliationDifference struct {
	Kind     string `json:"kind"`
	Asset    string `json:"asset"`
	Actual   string `json:"actual"`
	Expected string `json:"expected"`
}

type ReconciliationReport struct {
	AccountID   string                     `json:"account_id"`
	CharacterID string                     `json:"character_id"`
	Revision    string                     `json:"revision"`
	Status      string                     `json:"status"`
	Repairable  bool                       `json:"repairable"`
	Differences []ReconciliationDifference `json:"differences"`
	Issues      []string                   `json:"issues"`
}

// Reconcile recomputes the report under the character lock. The use case
// commits the repair and its audit or rolls both back.
func (w Writer) Reconcile(ctx context.Context, owner, primaryCurrency, revision string,
	evidence ReconciliationEvidence) ([]ReconciliationDifference, error) {
	if w.tx == nil {
		return nil, ErrInvalid
	}
	report, err := ReadReconciliation(ctx, w.tx, owner, w.character, primaryCurrency, evidence)
	if err != nil {
		return nil, err
	}
	if report.Revision != revision {
		return nil, ErrReconciliationChanged
	}
	if !report.Repairable {
		return nil, ErrReconciliationUnavailable
	}
	for _, difference := range report.Differences {
		if err := w.rebuildAssetBalance(ctx, difference); err != nil {
			return nil, err
		}
	}
	return report.Differences, nil
}

type assetProjectionEntry struct {
	ReconciliationDifference
	LedgerEntries int64
}

// ReadReconciliation compares the current wallet and inventory against
// immutable ledger movements and the caller's receipt evidence.
func ReadReconciliation(ctx context.Context, tx *sql.Tx, owner, character, primaryCurrency string,
	evidence ReconciliationEvidence) (ReconciliationReport, error) {
	character, shared, err := InventoryOwner(ctx, tx, character)
	if err != nil {
		return ReconciliationReport{}, err
	}
	report := ReconciliationReport{
		AccountID: owner, CharacterID: character, Status: "balanced",
		Differences: make([]ReconciliationDifference, 0), Issues: make([]string, 0),
	}
	limit, unique := uint64(MaxWalletBalance), int64(MaxWalletCurrencies-1)
	if shared {
		limit, unique = math.MaxUint64, math.MaxInt64
	}
	rows, err := tx.QueryContext(ctx, assetProjectionStatement, character, strconv.FormatUint(limit, 10), unique, primaryCurrency)
	if err != nil {
		return report, err
	}
	entries := make([]assetProjectionEntry, 0)
	var count, latest int64
	var malformed, missing, outOfBounds bool
	for rows.Next() {
		var entry assetProjectionEntry
		var validBounds bool
		var malformedLedger bool
		if err := rows.Scan(&entry.Kind, &entry.Asset, &entry.Actual, &entry.Expected, &entry.LedgerEntries,
			&count, &latest, &malformedLedger, &validBounds); err != nil {
			rows.Close()
			return report, err
		}
		malformed = malformed || malformedLedger
		outOfBounds = outOfBounds || !validBounds
		if entry.Kind == "" {
			continue
		}
		switch entry.Kind {
		case currencyAssetKind:
			malformed = malformed || !ValidCurrency(entry.Asset)
		case itemAssetKind:
			malformed = malformed || !keys.Valid(entry.Asset, 64)
		}
		missing = missing || (entry.LedgerEntries == 0 && entry.Actual != "0")
		entries = append(entries, entry)
		if entry.Actual != entry.Expected {
			report.Differences = append(report.Differences, entry.ReconciliationDifference)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return report, err
	}
	if missing {
		report.Issues = append(report.Issues, "balance_without_ledger")
	}
	if outOfBounds {
		report.Issues = append(report.Issues, "ledger_value_out_of_bounds")
	}
	if malformed {
		report.Issues = append(report.Issues, "malformed_ledger")
	}
	var itemDifferences []string
	for _, difference := range report.Differences {
		if difference.Kind == itemAssetKind {
			itemDifferences = append(itemDifferences, difference.Asset)
		}
	}
	if len(itemDifferences) > 0 {
		var equipment bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM asset_equipment WHERE character_id=$1 AND item_key=ANY($2::varchar[])
			UNION ALL SELECT 1 FROM asset_ledger WHERE character_id=$1 AND source='craft' AND item_key=ANY($2::varchar[])
			UNION ALL SELECT 1 FROM asset_inventory_settings r CROSS JOIN unnest($2::varchar[]) item
			WHERE r.items->item->>'category' IN ('relic','light_cone'))`, character, itemDifferences).Scan(&equipment)
		if err != nil {
			return report, err
		}
		if equipment {
			report.Issues = append(report.Issues, "equipment_instances_require_inspection")
		}
	}
	if evidence != nil {
		issues, err := evidence(ctx, tx, character)
		report.Issues = append(report.Issues, issues...)
		if err != nil {
			return report, err
		}
	}
	slices.Sort(report.Issues)
	report.Issues = slices.Compact(report.Issues)
	switch {
	case len(report.Issues) > 0:
		report.Status = "unverified"
	case len(report.Differences) > 0:
		report.Status, report.Repairable = "drift", true
	}
	// Rebind the request to the current observed values, ledger totals, ledger
	// progress and evidence findings. An offsetting pair of newly posted
	// changes also invalidates the previous report.
	revisionData, err := json.Marshal(struct {
		Report        ReconciliationReport
		Entries       []assetProjectionEntry
		Count, Latest int64
	}{report, entries, count, latest})
	if err != nil {
		return report, err
	}
	digest := sha256.Sum256(revisionData)
	report.Revision = hex.EncodeToString(digest[:])
	return report, nil
}

const assetProjectionStatement = `WITH ledger AS MATERIALIZED (
	SELECT id, wallet_delta_count, item_key, item_delta FROM asset_ledger WHERE character_id = $1
), currency_lines AS MATERIALIZED (
	SELECT d.ledger_id, d.currency_key, d.delta FROM ledger l
	JOIN asset_ledger_wallet_deltas d ON d.ledger_id = l.id
), counts AS (
	SELECT ledger_id, COUNT(*) AS entries,
		BOOL_OR(delta = 0 OR delta NOT BETWEEN -($2::text::numeric) AND $2::text::numeric) AS malformed
	FROM currency_lines GROUP BY ledger_id
), totals AS (
	SELECT 'currency' AS kind, currency_key AS asset, SUM(delta) AS balance, COUNT(*) AS entries
	FROM currency_lines GROUP BY currency_key
	UNION ALL
	SELECT 'item', item_key, SUM(item_delta), COUNT(*) FILTER (WHERE item_delta <> 0)
	FROM ledger WHERE item_key <> '' GROUP BY item_key
), stock AS (
	SELECT item_key,quantity FROM item_stacks WHERE character_id=$1
	UNION ALL SELECT item_key,count(*) FROM asset_equipment WHERE character_id=$1 GROUP BY item_key
), held AS (
	SELECT 'currency' AS kind, currency_key AS asset, balance FROM wallets WHERE character_id = $1
	UNION ALL
	SELECT 'item', item_key, SUM(quantity) FROM stock GROUP BY item_key
), metadata AS (
	SELECT COUNT(*) AS count, COALESCE(MAX(l.id), 0) AS latest,
		COALESCE(BOOL_OR((l.item_key = '') <> (l.item_delta = 0)
			OR (l.wallet_delta_count = 0 AND l.item_delta = 0)
			OR l.item_delta NOT BETWEEN -1000000000000 AND 1000000000000
			OR l.wallet_delta_count <> COALESCE(c.entries, 0)
			OR COALESCE(c.malformed, FALSE)), FALSE) AS malformed,
		(SELECT COUNT(*) FROM totals t WHERE t.kind = 'currency' AND t.asset <> $4 AND t.balance > 0)
			<= $3::bigint AS allowed_currency_count
	FROM ledger l LEFT JOIN counts c ON c.ledger_id = l.id
)
SELECT COALESCE(t.kind, h.kind, ''), COALESCE(t.asset, h.asset, ''),
	COALESCE(h.balance, 0)::text, COALESCE(t.balance, 0)::text,
	COALESCE(t.entries, 0), m.count, m.latest, m.malformed,
	m.allowed_currency_count AND COALESCE(t.balance, 0) BETWEEN 0 AND $2::text::numeric
FROM metadata m LEFT JOIN (totals t FULL JOIN held h ON h.kind = t.kind AND h.asset = t.asset) ON TRUE
ORDER BY COALESCE(t.kind, h.kind) COLLATE "C", COALESCE(t.asset, h.asset) COLLATE "C"`

func (w Writer) rebuildAssetBalance(ctx context.Context, difference ReconciliationDifference) error {
	if difference.Kind == currencyAssetKind {
		expected, err := strconv.ParseUint(difference.Expected, 10, 64)
		if err != nil {
			return err
		}
		return writeWalletBalances(ctx, w.tx, w.character, WalletBalances{difference.Asset: expected})
	}
	expected, err := strconv.ParseInt(difference.Expected, 10, 64)
	if err != nil {
		return err
	}
	if expected == 0 {
		_, err := w.tx.ExecContext(ctx, `DELETE FROM item_stacks WHERE character_id = $1 AND item_key = $2`, w.character, difference.Asset)
		return err
	}
	rules, err := w.inventoryRules(ctx)
	if err != nil {
		return err
	}
	actual, err := strconv.ParseInt(difference.Actual, 10, 64)
	if err != nil {
		return err
	}
	if expected > actual {
		space, err := w.itemSpace(ctx, rules, difference.Asset, 0, nil)
		if err != nil {
			return err
		}
		if expected-actual > space.quantity {
			return ErrInventoryLimit
		}
	}
	_, err = w.tx.ExecContext(ctx, `INSERT INTO item_stacks (character_id, item_key, quantity,category) VALUES ($1, $2, $3,$4)
		ON CONFLICT (character_id, item_key) DO UPDATE SET quantity = EXCLUDED.quantity,category=EXCLUDED.category`, w.character, difference.Asset, expected, rules.Definition(difference.Asset).Category)
	return err
}
