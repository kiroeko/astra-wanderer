// Package commerce coordinates trusted provider evidence and asset delivery.
package commerce

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	orders "github.com/kiroeko/astra-wanderer/server/platform/services/economy/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var (
	ErrUnavailable   = errors.New("platform verification unavailable")
	ErrOrderReversed = orders.ErrOrderReversed
)

// PurchaseVerifier checks an order using the merchant's trusted purchase evidence.
type PurchaseVerifier interface {
	VerifyPurchase(context.Context, string) (VerifiedPurchase, error)
}

type VerifiedPurchase = orders.PurchaseEvidence
type Product = orders.Offer
type Receipt = orders.Receipt

type PurchaseProvider struct {
	Key           string
	Verify        PurchaseVerifier
	Products      map[string]Product
	Subscriptions map[string]subscriptions.Plan
}

type Purchases struct {
	db       *sql.DB
	currency string
}

func NewPurchases(db *sql.DB, currency string) (*Purchases, error) {
	if db == nil || !assets.ValidCurrency(currency) {
		return nil, errors.New("purchase fulfillment requires PostgreSQL and a reward currency")
	}
	return &Purchases{db: db, currency: currency}, nil
}

// Redeem verifies merchant evidence before applying it in the asset transaction.
func (s *Purchases) Redeem(ctx context.Context, config PurchaseProvider, order, account, character string) (Receipt, error) {
	if config.Verify == nil {
		return Receipt{}, ErrUnavailable
	}
	purchase, err := config.Verify.VerifyPurchase(ctx, order)
	if err != nil {
		return Receipt{}, err
	}
	if purchase.Order != order {
		return Receipt{}, identity.ErrForbidden
	}
	return s.ApplyVerified(ctx, config, purchase, account, character)
}

func lockAccount(ctx context.Context, tx *sql.Tx, account string) error {
	err := identity.LockAccounts(ctx, tx, account)
	if postgres.IsMissing(err) {
		return postgres.ErrNotFound
	}
	return err
}

func (s *Purchases) ApplyVerified(ctx context.Context, config PurchaseProvider, purchase VerifiedPurchase, account, character string) (Receipt, error) {
	if _, isSubscription := config.Subscriptions[purchase.Product]; isSubscription {
		return Receipt{}, identity.ErrForbidden
	}
	if err := economy.RequireCharacterOwner(ctx, s.db, account, character); err != nil {
		return Receipt{}, err
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (Receipt, error) {
		order, err := orders.LockOrderTx(ctx, tx, config.Key, purchase.Order)
		if err != nil {
			return Receipt{}, err
		}
		if err := lockAccount(ctx, tx, account); err != nil {
			return Receipt{}, err
		}
		if err := checkPlatformPurchaseOwner(ctx, tx, config.Key, account, purchase); err != nil {
			return Receipt{}, err
		}
		return order.Fulfill(ctx, purchase, account, character, config.Products[purchase.Product], func(receipt Receipt) error {
			writers, _, err := economy.LockCharacterOwners(ctx, tx, []string{character})
			if err != nil {
				return err
			}
			var credits assets.WalletAmounts
			if receipt.Gold != 0 {
				credits = assets.WalletAmounts{s.currency: receipt.Gold}
			}
			return economy.AssetError(writers.For(character).CreditReward(ctx, s.currency,
				"purchase", receipt.Provider+"/"+receipt.Order, credits, receipt.Item))
		})
	})
}

func checkPlatformPurchaseOwner(ctx context.Context, tx *sql.Tx, provider, account string, purchase VerifiedPurchase) error {
	if purchase.AccountID != "" {
		if purchase.AccountID != account || purchase.ExternalAccountID != "" {
			return identity.ErrForbidden
		}
		return nil
	}
	if !keys.Valid(purchase.ExternalAccountID, 96) {
		return identity.ErrForbidden
	}
	var linked string
	err := tx.QueryRowContext(ctx, `SELECT external_id FROM platform_identities WHERE provider_key = $1 AND account_id = $2`,
		provider, account).Scan(&linked)
	if postgres.IsMissing(err) || err == nil && linked != purchase.ExternalAccountID {
		return identity.ErrForbidden
	}
	return err
}

func ValidateProducts(products map[string]Product) error {
	for key, product := range products {
		if !keys.Valid(key, 64) || !ValidCurrency(product.Currency) || product.Amount <= 0 ||
			product.Gold < 0 || product.Gold > 1_000_000 || product.Item.Quantity < 0 || product.Item.Quantity > 1_000_000 ||
			product.Item.Quantity == 0 && product.Item.Key != "" || product.Item.Quantity > 0 && !keys.Valid(product.Item.Key, 64) ||
			product.Gold == 0 && product.Item.Quantity == 0 {
			return postgres.ErrInvalid
		}
	}
	return nil
}

func ValidCurrency(value string) bool { return orders.ValidCurrency(value) }
