// Package commerce mounts selected provider endpoints.
package commerce

import (
	"context"
	"errors"
	"maps"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

// ProviderInput exposes the selected provider to hooks without credentials.
type ProviderInput struct {
	Provider string `json:"provider"`
}

type PurchaseInput struct {
	ProviderInput
	CharacterID string `json:"character_id"`
}

type PurchaseView struct {
	Product string           `json:"product"`
	Gold    int64            `json:"gold"`
	Item    assets.ItemStack `json:"item"`
}

func RegisterPurchases(player httpapi.Player, purchases *commerce.Purchases, providers []commerce.PurchaseProvider,
	operation httpapi.GameOperation[PurchaseInput, PurchaseView]) error {
	if player == nil || purchases == nil {
		return errors.New("purchases require player authentication and verified fulfillment")
	}
	catalog := make(map[string]commerce.PurchaseProvider, len(providers))
	for _, provider := range providers {
		if _, exists := catalog[provider.Key]; exists || !keys.Valid(provider.Key, 24) || provider.Verify == nil || len(provider.Products) == 0 {
			return errors.New("invalid purchase provider")
		}
		if err := commerce.ValidateProducts(provider.Products); err != nil {
			return err
		}
		for product := range provider.Subscriptions {
			if _, exists := provider.Products[product]; exists {
				return errors.New("purchase and subscription products must have distinct keys")
			}
		}
		provider.Products = maps.Clone(provider.Products)
		provider.Subscriptions = maps.Clone(provider.Subscriptions)
		catalog[provider.Key] = provider
	}
	player("POST /v1/platforms/{provider}/purchases", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		provider, exists := catalog[r.PathValue("provider")]
		if !exists {
			return commerce.ErrUnavailable
		}
		var input struct {
			Order     string `json:"order_id"`
			Character string `json:"character_id"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Order, 64) || !keys.Valid(input.Character, 64) {
			return httpjson.ErrInvalid
		}
		target := PurchaseInput{ProviderInput{provider.Key}, input.Character}
		var receipt commerce.Receipt
		_, err := operation.Invoke(r.Context(), user, target,
			func(ctx context.Context, projected PurchaseInput) (PurchaseView, error) {
				if projected != target {
					return PurchaseView{}, httpjson.ErrInvalid
				}
				result, err := purchases.Redeem(ctx, provider, input.Order, user.ID, input.Character)
				receipt = result
				return PurchaseView{receipt.Product, receipt.Gold, receipt.Item}, err
			})
		return httpjson.OK(w, receipt, err)
	})
	return nil
}
