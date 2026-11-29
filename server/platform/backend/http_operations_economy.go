package backend

import (
	"database/sql"
	"net/http"

	economyhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/economy"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
)

type ManagedCharacter struct {
	Character Character       `json:"character"`
	Inventory Inventory       `json:"inventory"`
	Rewards   []RewardReceipt `json:"rewards"`
	Ledger    []AssetChange   `json:"ledger"`
}

func (a *API) registerOperationsEconomyRoutes() error {
	if err := economyhttp.RegisterOperatorLedger(a.operator, a.store.assetAdmin); err != nil {
		return err
	}
	if err := economyhttp.RegisterLedgerAnnotations(a.operator, a.store.assetAdmin); err != nil {
		return err
	}
	if err := economyhttp.RegisterReconciliation(a.operator, a.store.assetAdmin, a.reconciliationEvidence); err != nil {
		return err
	}
	a.registerRewardDeliveryRoutes()
	a.operator("GET /v1/admin/accounts/{account}/characters", "characters.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		characters, err := a.store.Characters(r.Context(), r.PathValue("account"))
		return Respond(w, characters, err)
	})
	a.operator("GET /v1/admin/characters/{character}", "characters.read", a.managedCharacter)
	return nil
}

func (a *API) managedCharacter(w http.ResponseWriter, r *http.Request, _ Identity) error {
	ctx := r.Context()
	id := r.PathValue("character")
	tx, err := a.store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	character, err := readCharacterByIDInTx(ctx, tx, id)
	if err != nil {
		return err
	}
	inventory, err := economyapp.ReadInventory(ctx, tx, id)
	if err != nil {
		return err
	}
	rewards, err := economyapp.ReadRewardReceipts(ctx, tx, id)
	if err != nil {
		return err
	}
	ledger, err := economyapp.ReadLedger(ctx, tx, id, 0)
	if err != nil {
		return err
	}
	return Respond(w, ManagedCharacter{Character: character, Inventory: inventory, Rewards: rewards, Ledger: ledger}, tx.Commit())
}
