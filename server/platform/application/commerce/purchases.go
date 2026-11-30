// Package commerce coordinates trusted provider evidence and asset delivery.
package commerce

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var (
	ErrUnavailable   = errors.New("platform verification unavailable")
	ErrOrderReversed = errors.New("platform order reversed")
)

// PurchaseVerifier checks an order using the merchant's trusted purchase evidence.
type PurchaseVerifier interface {
	VerifyPurchase(context.Context, string) (VerifiedPurchase, error)
}

type VerifiedPurchase struct {
	Order, Product, Currency string
	Amount                   int64
	// Set exactly one owner using verified merchant data.
	// ExternalAccountID refers to an identity linked under this provider's key.
	// AccountID is an Astra account confirmed by the merchant's order attribution.
	ExternalAccountID string
	AccountID         string
}

type Product struct {
	Currency string           `json:"currency"`
	Amount   int64            `json:"amount"`
	Gold     int64            `json:"gold"`
	Item     assets.ItemStack `json:"item"`
}

type Receipt struct {
	Provider  string           `json:"provider"`
	Order     string           `json:"order_id"`
	Character string           `json:"character_id"`
	Product   string           `json:"product"`
	Gold      int64            `json:"gold"`
	Item      assets.ItemStack `json:"item"`
}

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
		if err := LockOrderTx(ctx, tx, config.Key, purchase.Order); err != nil {
			return Receipt{}, err
		}
		if err := lockAccount(ctx, tx, account); err != nil {
			return Receipt{}, err
		}
		if err := checkPlatformPurchaseOwner(ctx, tx, config.Key, account, purchase); err != nil {
			return Receipt{}, err
		}
		var reversed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM platform_purchase_reversals
			WHERE provider_key = $1 AND order_id = $2 UNION ALL SELECT 1 FROM platform_unfulfilled_reversals
			WHERE provider_key = $1 AND order_id = $2)`, config.Key, purchase.Order).Scan(&reversed); err != nil {
			return Receipt{}, err
		}
		if reversed {
			return Receipt{}, ErrOrderReversed
		}
		out := Receipt{Provider: config.Key, Order: purchase.Order}
		var previous, currency string
		var amount int64
		err := tx.QueryRowContext(ctx, `SELECT account_id, character_id, product_key, gold, item_key, quantity, amount, currency FROM platform_purchases
			WHERE provider_key = $1 AND order_id = $2 FOR UPDATE`, config.Key, purchase.Order).
			Scan(&previous, &out.Character, &out.Product, &out.Gold, &out.Item.Key, &out.Item.Quantity, &amount, &currency)
		if err == nil {
			if previous != account || out.Character != character || out.Product != purchase.Product ||
				amount != purchase.Amount || currency != purchase.Currency {
				return Receipt{}, postgres.ErrConflict
			}
			return out, nil
		}
		if !postgres.IsMissing(err) {
			return Receipt{}, err
		}
		product, found := config.Products[purchase.Product]
		if !found || purchase.Amount != product.Amount || purchase.Currency != product.Currency {
			return Receipt{}, identity.ErrForbidden
		}
		out.Character, out.Product, out.Gold, out.Item = character, purchase.Product, product.Gold, product.Item
		writers, _, err := economy.LockCharacterOwners(ctx, tx, []string{character})
		if err != nil {
			return Receipt{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform_purchases
			(provider_key, order_id, account_id, character_id, product_key, gold, item_key, quantity, amount, currency, external_owner_hash)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`, out.Provider, out.Order, account, character, out.Product,
			out.Gold, out.Item.Key, out.Item.Quantity, purchase.Amount, purchase.Currency, identity.ProviderOwnerHash(purchase.ExternalAccountID)); err != nil {
			return Receipt{}, postgres.DuplicateRecord(err)
		}
		var credits assets.WalletAmounts
		if out.Gold != 0 {
			credits = assets.WalletAmounts{s.currency: out.Gold}
		}
		err = economy.AssetError(writers.For(character).CreditReward(ctx, s.currency,
			"purchase", out.Provider+"/"+out.Order, credits, out.Item))
		return out, err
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

func LockOrderTx(ctx context.Context, tx *sql.Tx, provider, order string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "platform-order:"+provider+"/"+order)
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

func ValidCurrency(value string) bool {
	return len(value) == 3 && strings.IndexFunc(value, func(r rune) bool { return r < 'A' || r > 'Z' }) == -1
}
