package game

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (start PlayerStart) inventoryRules() assets.InventoryRules {
	rules, _ := start.inventory.Normalize()
	if start.profiles.RenameItem != "" && !start.profiles.DistributeRenameItem {
		item := rules.Definition(start.profiles.RenameItem)
		item.GrantDisabled = true
		rules.Items[start.profiles.RenameItem] = item
	}
	return rules
}

func (start PlayerStart) WithInventory(input *assets.InventoryRules, growth GrowthRules) (PlayerStart, error) {
	rules := assets.DefaultInventoryRules()
	if input != nil {
		var err error
		rules, err = input.Normalize()
		if err != nil {
			return PlayerStart{}, err
		}
	}
	for _, spec := range growth.Equipment {
		item, defined := rules.Items[spec.Key]
		if defined && item.Category != spec.category() {
			return PlayerStart{}, fmt.Errorf("equipment %q must use category %s", spec.Key, spec.category())
		}
		rules.Items[spec.Key] = spec.assetDefinition()
	}
	for _, material := range growth.ExperienceMaterials {
		if rules.Definition(material.Key).Category != assets.Material {
			return PlayerStart{}, fmt.Errorf("experience item %q must be a backpack material", material.Key)
		}
	}
	start.inventory = rules
	return start, nil
}

func (start PlayerStart) ValidateAcquisitionInventory(templates TemplateCatalog, overflow DuplicateOverflowSpec) error {
	rules := start.inventoryRules()
	check := func(key string) error {
		definition := rules.Definition(key)
		if definition.GrantDisabled || definition.Category != assets.Material && definition.Category != assets.Food {
			return fmt.Errorf("repeatable character reward %q must be an available stackable item", key)
		}
		return nil
	}
	for _, template := range templates.Definitions() {
		if template.ConstellationMaterial != "" {
			if err := check(template.ConstellationMaterial); err != nil {
				return fmt.Errorf("template %q: %w", template.Key, err)
			}
		}
	}
	if err := check(overflow.DrawItem); err != nil {
		return err
	}
	for _, quest := range start.quests {
		if quest.Reward == nil || quest.Reward.CharacterTemplate == "" {
			continue
		}
		key := quest.Reward.CharacterTemplate
		template, found := templates.lookup(key)
		if !found {
			return fmt.Errorf("quest %q names unknown character template %q", quest.Key, key)
		}
		for _, conversion := range []acquisitionReceipt{
			{Item: &assets.ItemStack{Key: template.ConstellationMaterial, Quantity: 1}},
			{Item: &assets.ItemStack{Key: overflow.DrawItem, Quantity: 1}, Currency: overflow.Currency, Points: overflow.Points},
		} {
			if err := rules.ValidateReward(quest.Reward.bundleWithAcquisition(conversion)); err != nil {
				return fmt.Errorf("quest %q reward with a repeated character: %w", quest.Key, err)
			}
		}
	}
	return nil
}

func (start PlayerStart) PrepareInventory(ctx context.Context, db *sql.DB) error {
	return assets.ConfigureInventory(ctx, db, start.inventoryRules())
}

var (
	errBackpackFull   = &httpapi.HTTPError{Status: http.StatusConflict, Code: "inventory_full", Message: "make space in the backpack or currency balance"}
	errStackMissing   = &httpapi.HTTPError{Status: http.StatusConflict, Code: "inventory_quantity_missing", Message: "the backpack has fewer items than requested"}
	errProtectedStack = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "inventory_item_protected", Message: "this important item cannot be destroyed"}
	errMailPending    = &httpapi.HTTPError{Status: http.StatusConflict, Code: "mail_has_attachments", Message: "claim the remaining attachments before deleting this mail"}
)

func inventoryError(err error) error {
	switch {
	case errors.Is(err, assets.ErrInventoryLimit), errors.Is(err, assets.ErrBalanceLimit):
		return errBackpackFull
	case errors.Is(err, assets.ErrProtectedItem):
		return errProtectedStack
	case errors.Is(err, assets.ErrEquipmentLocked):
		return errEquipmentLocked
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

func (s *Service) registerInventory(routes PlayerRoutes) {
	routes.Protect("GET /v1/player-save/inventory", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		result, err := s.readBackpack(r.Context(), user.ID)
		return httpjson.OK(w, result, err)
	})
	routes.Protect("POST /v1/player-save/inventory/destroy", s.destroyInventoryStock)
	routes.Protect("GET /v1/player-save/mail", s.listInventoryMail)
	routes.Protect("POST /v1/player-save/mail/{mail}/claim", s.claimInventoryMail)
	routes.Protect("DELETE /v1/player-save/mail/{mail}", s.deleteInventoryMail)
}

func (s *Service) readBackpack(ctx context.Context, account string) (assets.Backpack, error) {
	tx, err := s.Store.DB().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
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

func lockSessionBackpack(ctx context.Context, tx *sql.Tx, user identity.Identity) (assets.Writer, error) {
	if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
		if postgres.IsMissing(err) {
			err = identity.ErrForbidden
		}
		return assets.Writer{}, err
	}
	if err := identity.LockGameSession(ctx, tx, user); err != nil {
		return assets.Writer{}, err
	}
	return lockPlayerBackpack(ctx, tx, user.ID)
}

type destroyStockRequest struct {
	Item      string `json:"item,omitempty"`
	Quantity  int64  `json:"quantity,omitempty"`
	Equipment string `json:"equipment,omitempty"`
}

func (s *Service) destroyInventoryStock(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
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
		backpack, err := assets.AccountBackpack(ctx, s.Store.DB(), user.ID)
		if err != nil {
			return err
		}
		_, err = s.executeGrowth(ctx, user.ID, growthReceipt("inventory-destroy/"+key, 0),
			growthRequest{Character: backpack, Operation: "equipment-destroy", Item: input.Equipment},
			growthAuthority{caller: &user, inventoryReceipt: key})
		return httpjson.OK(w, input, inventoryError(err))
	}
	result, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (destroyStockRequest, error) {
		writer, err := lockSessionBackpack(ctx, tx, user)
		if err != nil {
			return destroyStockRequest{}, err
		}
		destroyed, err := writer.DestroyStack(ctx, key, assets.ItemStack{Key: input.Item, Quantity: input.Quantity})
		if err == nil && !destroyed {
			err = errStackMissing
		}
		return input, err
	})
	return httpjson.OK(w, result, inventoryError(err))
}

func (s *Service) listInventoryMail(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		var err error
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			return postgres.ErrInvalid
		}
	}
	ctx := r.Context()
	character, err := assets.AccountBackpack(ctx, s.Store.DB(), user.ID)
	if err != nil {
		return err
	}
	result, err := assets.ReadMail(ctx, s.Store.DB(), character, before)
	return httpjson.OK(w, result, err)
}

func (s *Service) claimInventoryMail(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	mail, err := strconv.ParseInt(r.PathValue("mail"), 10, 64)
	key := r.Header.Get("Idempotency-Key")
	if err != nil || mail <= 0 || !keys.Valid(key, 96) {
		return postgres.ErrInvalid
	}
	ctx := r.Context()
	result, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (assets.RewardBundle, error) {
		writer, err := lockSessionBackpack(ctx, tx, user)
		if err != nil {
			return assets.RewardBundle{}, err
		}
		return writer.ClaimMail(ctx, mail, key)
	})
	return httpjson.OK(w, result, inventoryError(err))
}

func (s *Service) deleteInventoryMail(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	mail, err := strconv.ParseInt(r.PathValue("mail"), 10, 64)
	if err != nil || mail <= 0 {
		return postgres.ErrInvalid
	}
	ctx := r.Context()
	_, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		writer, err := lockSessionBackpack(ctx, tx, user)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writer.DeleteMail(ctx, mail)
	})
	if err != nil {
		return inventoryError(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Service) PruneInventoryMail(ctx context.Context) error {
	return assets.PruneExpiredMail(ctx, s.Store.DB())
}
