package backend

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
)

type ManagedCharacter struct {
	Character Character       `json:"character"`
	Inventory Inventory       `json:"inventory"`
	Rewards   []RewardReceipt `json:"rewards"`
	Ledger    []AssetChange   `json:"ledger"`
}

func (a *API) registerOperationsEconomyRoutes() {
	a.registerRewardDeliveryRoutes()
	a.registerAssetReconciliationRoutes()
	a.registerLedgerAnnotationRoutes()
	a.operator("GET /v1/admin/accounts/{account}/ledger", "characters.read", a.operatorAccountLedger)
	a.operator("GET /v1/admin/accounts/{account}/characters", "characters.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		characters, err := a.store.Characters(r.Context(), r.PathValue("account"))
		return Respond(w, characters, err)
	})
	a.operator("GET /v1/admin/characters/{character}", "characters.read", a.managedCharacter)
	a.operator("GET /v1/admin/characters/{character}/ledger", "characters.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		var before uint64
		if raw := r.URL.Query().Get("before"); raw != "" {
			var err error
			if before, err = strconv.ParseUint(raw, 10, 64); err != nil {
				return ErrInvalid
			}
		}
		items, err := a.store.CharacterAssetLedger(r.Context(), r.PathValue("character"), before)
		return Respond(w, items, err)
	})
	a.operator("POST /v1/admin/characters/{character}/grants", "characters.grant", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		var input assets.Grant
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		access, valid := tokenHash(token)
		if !valid {
			return ErrUnauthorized
		}
		receipt, err := a.store.grantAssets(r.Context(), actor, access, r.PathValue("character"), r.Header.Get("Idempotency-Key"), input)
		return Respond(w, receipt, err)
	})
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
	ledger, err := assetHistory(ctx, tx, id, 0)
	if err != nil {
		return err
	}
	return Respond(w, ManagedCharacter{Character: character, Inventory: inventory, Rewards: rewards, Ledger: ledger}, tx.Commit())
}
