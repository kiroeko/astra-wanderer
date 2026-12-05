package backpack

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var ErrEquipmentLocked = &httpapi.HTTPError{Status: http.StatusConflict, Code: "equipment_locked",
	Message: "unlock the equipment before consuming or destroying it"}

var (
	errBackpackFull   = &httpapi.HTTPError{Status: http.StatusConflict, Code: "inventory_full", Message: "make space in the backpack or currency balance"}
	errStackMissing   = &httpapi.HTTPError{Status: http.StatusConflict, Code: "inventory_quantity_missing", Message: "the backpack has fewer items than requested"}
	errProtectedStack = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "inventory_item_protected", Message: "this important item cannot be destroyed"}
	errMailPending    = &httpapi.HTTPError{Status: http.StatusConflict, Code: "mail_has_attachments", Message: "claim the remaining attachments before deleting this mail"}
)

func HTTPError(err error) error {
	switch {
	case errors.Is(err, assets.ErrInventoryLimit), errors.Is(err, assets.ErrBalanceLimit):
		return errBackpackFull
	case errors.Is(err, assets.ErrProtectedItem):
		return errProtectedStack
	case errors.Is(err, assets.ErrEquipmentLocked):
		return ErrEquipmentLocked
	case errors.Is(err, assets.ErrMailHasAttachments):
		return errMailPending
	case errors.Is(err, assets.ErrReceiptConflict):
		return postgres.ErrConflict
	case errors.Is(err, assets.ErrInvalid):
		return postgres.ErrInvalid
	default:
		return err
	}
}

func LockTx(ctx context.Context, tx *sql.Tx, account string) (assets.Writer, error) {
	backpack, err := assets.AccountBackpack(ctx, tx, account)
	if err != nil {
		return assets.Writer{}, err
	}
	return assets.LockCharacterTx(ctx, tx, backpack)
}

// DestroyEquipment applies the role and room consequences of removing an equipment instance.
type DestroyEquipment func(ctx context.Context, user identity.Identity, instance, request string) error

func RegisterRoutes(protect httpapi.Player, db *sql.DB, destroyEquipment DestroyEquipment) {
	protect("GET /v1/player-save/inventory", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		result, err := Read(r.Context(), db, user.ID)
		return httpjson.OK(w, result, err)
	})
	protect("POST /v1/player-save/inventory/destroy", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		return destroyStock(w, r, user, db, destroyEquipment)
	})
}

func Read(ctx context.Context, db *sql.DB, account string) (assets.Backpack, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return assets.Backpack{}, err
	}
	defer tx.Rollback()
	character, err := assets.AccountBackpack(ctx, tx, account)
	if err != nil {
		return assets.Backpack{}, err
	}
	result, err := assets.ReadBackpack(ctx, tx, character)
	if err != nil {
		return assets.Backpack{}, err
	}
	for i := range result.Equipment {
		result.Equipment[i].Data = nil // The growth view exposes the unlocked rolls.
	}
	return result, tx.Commit()
}

func LockSessionTx(ctx context.Context, tx *sql.Tx, user identity.Identity) (assets.Writer, error) {
	if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
		if postgres.IsMissing(err) {
			err = identity.ErrForbidden
		}
		return assets.Writer{}, err
	}
	if err := identity.LockGameSession(ctx, tx, user); err != nil {
		return assets.Writer{}, err
	}
	return LockTx(ctx, tx, user.ID)
}

type destroyStockRequest struct {
	Item      string `json:"item,omitempty"`
	Quantity  int64  `json:"quantity,omitempty"`
	Equipment string `json:"equipment,omitempty"`
}

func destroyStock(w http.ResponseWriter, r *http.Request, user identity.Identity, db *sql.DB, destroyEquipment DestroyEquipment) error {
	var input destroyStockRequest
	key := r.Header.Get("Idempotency-Key")
	if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(key, 96) ||
		(input.Equipment == "") == (input.Item == "") ||
		input.Equipment != "" && (!keys.Valid(input.Equipment, 64) || input.Quantity != 0) ||
		input.Item != "" && (!keys.Valid(input.Item, 64) || input.Quantity < 1 || input.Quantity > assets.StackLimit) {
		return postgres.ErrInvalid
	}
	ctx := r.Context()
	if input.Equipment != "" {
		err := destroyEquipment(ctx, user, input.Equipment, key)
		return httpjson.OK(w, input, HTTPError(err))
	}
	result, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (destroyStockRequest, error) {
		writer, err := LockSessionTx(ctx, tx, user)
		if err != nil {
			return destroyStockRequest{}, err
		}
		destroyed, err := writer.DestroyStack(ctx, key, assets.ItemStack{Key: input.Item, Quantity: input.Quantity})
		if err == nil && !destroyed {
			err = errStackMissing
		}
		return input, err
	})
	return httpjson.OK(w, result, HTTPError(err))
}

func ValidRewardItems(reward []assets.ItemStack) bool {
	if len(reward) == 0 || len(reward) > 16 {
		return false
	}
	seen := make(map[string]bool, len(reward))
	for _, item := range reward {
		if seen[item.Key] || !assets.ValidBundle(nil, item) {
			return false
		}
		seen[item.Key] = true
	}
	return true
}
