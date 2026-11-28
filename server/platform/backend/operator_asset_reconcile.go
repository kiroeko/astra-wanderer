package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

const assetReconcilePermission = "characters.reconcile"

const (
	currencyAssetKind = "currency"
	itemAssetKind     = "item"
)

var errAssetReconciliationUnavailable = &HTTPError{
	Status: http.StatusConflict, Code: "asset_reconciliation_unavailable",
	Message: "the report has no repairable differences",
}

// AssetReconciliationEvidence checks the game's own immutable receipts in the
// reconciliation snapshot. The platform does not depend on game tables.
type AssetReconciliationEvidence func(context.Context, *sql.Tx, string) ([]string, error)

type assetReconciliationDifference struct {
	Kind     string `json:"kind"`
	Asset    string `json:"asset"`
	Actual   string `json:"actual"`
	Expected string `json:"expected"`
}

type assetReconciliationReport struct {
	AccountID   string                          `json:"account_id"`
	CharacterID string                          `json:"character_id"`
	Revision    string                          `json:"revision"`
	Status      string                          `json:"status"`
	Repairable  bool                            `json:"repairable"`
	Differences []assetReconciliationDifference `json:"differences"`
	Issues      []string                        `json:"issues"`
}

type assetReconciliationReceipt struct {
	AccountID   string `json:"account_id"`
	CharacterID string `json:"character_id"`
	Adjusted    int    `json:"adjusted"`
}

func (a *API) registerAssetReconciliationRoutes() {
	const character = "/v1/admin/characters/{character}/reconciliation"
	a.operator("GET "+character, "characters.read", a.operatorCharacterReconciliation)
	a.operator("POST "+character, assetReconcilePermission, a.reconcileOperatorCharacter)
	a.operator("GET /v1/admin/accounts/{account}/reconciliation", "characters.read", a.operatorAccountReconciliation)
}

func (a *API) operatorCharacterReconciliation(w http.ResponseWriter, r *http.Request, actor Identity) error {
	character := r.PathValue("character")
	if !ValidKey(character, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	ctx := r.Context()
	tx, err := a.store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireOperatorPermissions(ctx, tx, actor, "characters.read"); err != nil {
		return err
	}
	owner, err := reconciliationOwner(ctx, tx, character)
	if err != nil {
		return err
	}
	report, err := a.readAssetReconciliation(ctx, tx, owner, character)
	if err != nil {
		return err
	}
	return Respond(w, report, tx.Commit())
}

func (a *API) operatorAccountReconciliation(w http.ResponseWriter, r *http.Request, actor Identity) error {
	account := r.PathValue("account")
	if !ValidKey(account, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	ctx := r.Context()
	tx, err := a.store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireOperatorPermissions(ctx, tx, actor, "characters.read"); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL)`,
		account).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM characters WHERE account_id = $1 ORDER BY id`, account)
	if err != nil {
		return err
	}
	ids := make([]string, 0, maxCharactersPerAccount)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	reports := make([]assetReconciliationReport, 0, len(ids))
	for _, character := range ids {
		report, err := a.readAssetReconciliation(ctx, tx, account, character)
		if err != nil {
			return err
		}
		reports = append(reports, report)
	}
	return Respond(w, struct {
		Characters []assetReconciliationReport `json:"characters"`
	}{reports}, tx.Commit())
}

func reconciliationOwner(ctx context.Context, tx *sql.Tx, character string) (string, error) {
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT c.account_id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = $1 AND a.deletion_requested_at IS NULL`, character).Scan(&owner)
	if IsMissing(err) {
		return "", ErrNotFound
	}
	return owner, err
}

func (a *API) reconcileOperatorCharacter(w http.ResponseWriter, r *http.Request, actor Identity) error {
	character := r.PathValue("character")
	if !ValidKey(character, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	var input struct {
		Revision string `json:"revision"`
		Reason   string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	revision, err := hex.DecodeString(input.Revision)
	if err != nil || len(revision) != sha256.Size || hex.EncodeToString(revision) != input.Revision {
		return ErrInvalid
	}
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	access, valid := tokenHash(token)
	if !valid {
		return ErrUnauthorized
	}
	ctx := r.Context()
	var owner string
	guard := func(tx *sql.Tx) error {
		var err error
		owner, err = reconciliationOwner(ctx, tx, character)
		if err != nil {
			return err
		}
		if err := lockEconomyAccounts(ctx, tx, nil, nil, []string{actor.ID, owner}); err != nil {
			return err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, assetReconcilePermission); err != nil {
			return err
		}
		if err := lockAccessSession(ctx, tx, actor, access); err != nil {
			return err
		}
		return lockCharacters(ctx, tx, []string{character})
	}
	details := struct {
		Revision    string                          `json:"revision"`
		Differences []assetReconciliationDifference `json:"differences,omitempty"`
	}{Revision: input.Revision}
	receipt, err := recordOperatorChange(ctx, a.store, actor, assetReconcilePermission, r.Header.Get("Idempotency-Key"),
		"reconcile_character_assets", character, input.Reason, &details, func(tx *sql.Tx) (assetReconciliationReceipt, error) {
			report, err := a.readAssetReconciliation(ctx, tx, owner, character)
			if err != nil {
				return assetReconciliationReceipt{}, err
			}
			if report.Revision != input.Revision {
				return assetReconciliationReceipt{}, ErrConflict
			}
			if !report.Repairable {
				return assetReconciliationReceipt{}, errAssetReconciliationUnavailable
			}
			for _, difference := range report.Differences {
				if err := rebuildAssetBalance(ctx, tx, character, difference); err != nil {
					return assetReconciliationReceipt{}, err
				}
			}
			details.Differences = report.Differences
			return assetReconciliationReceipt{owner, character, len(report.Differences)}, nil
		}, guard)
	return Respond(w, receipt, err)
}

type assetProjectionEntry struct {
	assetReconciliationDifference
	LedgerEntries int64
}

func (a *API) readAssetReconciliation(ctx context.Context, tx *sql.Tx, owner, character string) (assetReconciliationReport, error) {
	report := assetReconciliationReport{
		AccountID: owner, CharacterID: character, Status: "balanced",
		Differences: make([]assetReconciliationDifference, 0), Issues: make([]string, 0),
	}
	rows, err := tx.QueryContext(ctx, assetProjectionStatement, character, maxWalletBalance, maxWalletCurrencies-1, GoldCurrency)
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
			malformed = malformed || !validCurrencyKey(entry.Asset)
		case itemAssetKind:
			malformed = malformed || !ValidKey(entry.Asset, 64)
		}
		missing = missing || (entry.LedgerEntries == 0 && entry.Actual != "0")
		entries = append(entries, entry)
		if entry.Actual != entry.Expected {
			report.Differences = append(report.Differences, entry.assetReconciliationDifference)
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
	issues, err := readAssetReceiptIssues(ctx, tx, character)
	if err != nil {
		return report, err
	}
	report.Issues = append(report.Issues, issues...)
	if a.assetEvidence != nil {
		issues, err := a.assetEvidence(ctx, tx, character)
		if err != nil {
			return report, err
		}
		report.Issues = append(report.Issues, issues...)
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
		Report        assetReconciliationReport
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
		BOOL_OR(delta = 0 OR delta NOT BETWEEN -($2::bigint) AND $2::bigint) AS malformed
	FROM currency_lines GROUP BY ledger_id
), totals AS (
	SELECT 'currency' AS kind, currency_key AS asset, SUM(delta) AS balance, COUNT(*) AS entries
	FROM currency_lines GROUP BY currency_key
	UNION ALL
	SELECT 'item', item_key, SUM(item_delta), COUNT(*) FILTER (WHERE item_delta <> 0)
	FROM ledger WHERE item_key <> '' GROUP BY item_key
), held AS (
	SELECT 'currency' AS kind, currency_key AS asset, balance FROM wallets WHERE character_id = $1
	UNION ALL
	SELECT 'item', item_key, quantity FROM item_stacks WHERE character_id = $1
), metadata AS (
	SELECT COUNT(*) AS count, COALESCE(MAX(l.id), 0) AS latest,
		COALESCE(BOOL_OR((l.item_key = '') <> (l.item_delta = 0)
			OR (l.wallet_delta_count = 0 AND l.item_delta = 0)
			OR l.item_delta NOT BETWEEN -($2::bigint) AND $2::bigint
			OR l.wallet_delta_count <> COALESCE(c.entries, 0)
			OR COALESCE(c.malformed, FALSE)), FALSE) AS malformed,
		(SELECT COUNT(*) FROM totals t WHERE t.kind = 'currency' AND t.asset <> $4 AND t.balance > 0)
			<= $3::bigint AS allowed_currency_count
	FROM ledger l LEFT JOIN counts c ON c.ledger_id = l.id
)
SELECT COALESCE(t.kind, h.kind, ''), COALESCE(t.asset, h.asset, ''),
	COALESCE(h.balance, 0)::text, COALESCE(t.balance, 0)::text,
	COALESCE(t.entries, 0), m.count, m.latest, m.malformed,
	m.allowed_currency_count AND COALESCE(t.balance, 0) BETWEEN 0 AND $2::bigint
FROM metadata m LEFT JOIN (totals t FULL JOIN held h ON h.kind = t.kind AND h.asset = t.asset) ON TRUE
ORDER BY COALESCE(t.kind, h.kind) COLLATE "C", COALESCE(t.asset, h.asset) COLLATE "C"`

func rebuildAssetBalance(ctx context.Context, tx *sql.Tx, character string, difference assetReconciliationDifference) error {
	expected, err := strconv.ParseInt(difference.Expected, 10, 64)
	if err != nil {
		return err
	}
	if difference.Kind == currencyAssetKind {
		return setWalletBalance(ctx, tx, character, difference.Asset, expected)
	}
	if expected == 0 {
		_, err := tx.ExecContext(ctx, `DELETE FROM item_stacks WHERE character_id = $1 AND item_key = $2`, character, difference.Asset)
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO item_stacks (character_id, item_key, quantity) VALUES ($1, $2, $3)
		ON CONFLICT (character_id, item_key) DO UPDATE SET quantity = EXCLUDED.quantity`, character, difference.Asset, expected)
	return err
}
