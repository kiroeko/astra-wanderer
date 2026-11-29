package backend

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
)

const assetReconcilePermission = "characters.reconcile"

var errAssetReconciliationUnavailable = &HTTPError{
	Status: http.StatusConflict, Code: "asset_reconciliation_unavailable",
	Message: "the report has no repairable differences",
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
	owner, err := activeCharacterOwner(ctx, tx, character)
	if err != nil {
		return err
	}
	report, err := assets.ReadReconciliation(ctx, tx, owner, character, GoldCurrency, a.reconciliationEvidence)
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
	reports := make([]assets.ReconciliationReport, 0, len(ids))
	for _, character := range ids {
		report, err := assets.ReadReconciliation(ctx, tx, account, character, GoldCurrency, a.reconciliationEvidence)
		if err != nil {
			return err
		}
		reports = append(reports, report)
	}
	return Respond(w, struct {
		Characters []assets.ReconciliationReport `json:"characters"`
	}{reports}, tx.Commit())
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
		owner, err = activeCharacterOwner(ctx, tx, character)
		if err != nil {
			return err
		}
		if err := economyapp.LockAccounts(ctx, tx, nil, nil, []string{actor.ID, owner}); err != nil {
			return err
		}
		if err := requireOperatorPermissions(ctx, tx, actor, assetReconcilePermission); err != nil {
			return err
		}
		if err := lockAccessSession(ctx, tx, actor, access); err != nil {
			return err
		}
		return economyapp.LockCharacters(ctx, tx, []string{character})
	}
	details := struct {
		Revision    string                            `json:"revision"`
		Differences []assets.ReconciliationDifference `json:"differences,omitempty"`
	}{Revision: input.Revision}
	receipt, err := recordOperatorChange(ctx, a.store, actor, assetReconcilePermission, r.Header.Get("Idempotency-Key"),
		"reconcile_character_assets", character, input.Reason, &details, func(tx *sql.Tx) (assetReconciliationReceipt, error) {
			differences, err := assets.ApplyReconciliation(ctx, tx, owner, character, GoldCurrency, input.Revision, a.reconciliationEvidence)
			switch err {
			case assets.ErrReconciliationChanged:
				return assetReconciliationReceipt{}, ErrConflict
			case assets.ErrReconciliationUnavailable:
				return assetReconciliationReceipt{}, errAssetReconciliationUnavailable
			case nil:
				details.Differences = differences
				return assetReconciliationReceipt{owner, character, len(differences)}, nil
			default:
				return assetReconciliationReceipt{}, assetError(err)
			}
		}, guard)
	return Respond(w, receipt, err)
}
