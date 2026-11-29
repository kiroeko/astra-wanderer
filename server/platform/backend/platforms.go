package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

var errPlatformUnavailable = errors.New("platform verification unavailable")

// PlatformIdentityVerifier checks a publisher-scoped credential and returns its external identity.
type PlatformIdentityVerifier interface {
	VerifyIdentity(context.Context, string) (string, error)
}

// PlatformPurchaseVerifier checks an order using the merchant's trusted purchase evidence.
type PlatformPurchaseVerifier interface {
	VerifyPurchase(context.Context, string) (VerifiedPurchase, error)
}

// PlatformOrderVerifier reads merchant settlement status for a fulfilled order.
type PlatformOrderVerifier interface {
	VerifyOrder(context.Context, string) (VerifiedPlatformOrder, error)
}

type PlatformRefundRequester interface {
	RequestRefund(context.Context, string) error
}

type PlatformOrderState string

const (
	PlatformOrderPaid        PlatformOrderState = "paid"
	PlatformOrderRefunded    PlatformOrderState = "refund"
	PlatformOrderChargedBack PlatformOrderState = "chargeback"
)

type VerifiedPlatformOrder struct {
	Purchase VerifiedPurchase
	State    PlatformOrderState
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

type PlatformProduct struct {
	Currency string    `json:"currency"`
	Amount   int64     `json:"amount"`
	Gold     int64     `json:"gold"`
	Item     ItemStack `json:"item"`
}

type PlatformConfig struct {
	Key               string
	CommerceScope     string
	IdentityVerifier  PlatformIdentityVerifier
	PurchaseVerifier  PlatformPurchaseVerifier
	OrderVerifier     PlatformOrderVerifier
	RefundRequester   PlatformRefundRequester
	AgreementProvider PlatformAgreementProvider
	Products          map[string]PlatformProduct
	Subscriptions     map[string]PlatformSubscriptionPlan
	Report            PlatformReportConfig
}

type PlatformReceipt struct {
	Provider  string    `json:"provider"`
	Order     string    `json:"order_id"`
	Character string    `json:"character_id"`
	Product   string    `json:"product"`
	Gold      int64     `json:"gold"`
	Item      ItemStack `json:"item"`
}

func (a *API) registerPlatforms(configs []PlatformConfig) error {
	platforms := make(map[string]PlatformConfig, len(configs))
	for _, config := range configs {
		if _, exists := platforms[config.Key]; exists || !ValidKey(config.Key, 24) ||
			config.IdentityVerifier == nil && config.PurchaseVerifier == nil && config.OrderVerifier == nil &&
				config.AgreementProvider == nil && config.Report.Provider == nil ||
			config.RefundRequester != nil && config.OrderVerifier == nil ||
			(config.PurchaseVerifier != nil) != (len(config.Products) > 0) {
			return ErrInvalid
		}
		if err := ValidatePlatformProducts(config.Products); err != nil {
			return err
		}
		config.Products = maps.Clone(config.Products)
		if err := ValidatePlatformSubscriptionPlans(config.Subscriptions); err != nil {
			return err
		}
		for key := range config.Subscriptions {
			if _, exists := config.Products[key]; exists {
				return ErrInvalid
			}
		}
		if err := config.Report.validate(); err != nil {
			return err
		}
		if config.CommerceScope != "" && !ValidKey(config.CommerceScope, 96) {
			return ErrInvalid
		}
		config.Subscriptions = maps.Clone(config.Subscriptions)
		platforms[config.Key] = config
	}
	a.platforms = platforms
	return nil
}

func (a *API) bindPlatformCommerceScopes() error {
	for _, config := range a.platforms {
		if config.PurchaseVerifier == nil && config.OrderVerifier == nil &&
			config.AgreementProvider == nil && config.Report.Provider == nil {
			continue
		}
		scope := config.CommerceScope
		if scope == "" {
			scope = config.Key
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		err := a.store.bindPlatformCommerceScope(ctx, config.Key, scope)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) bindPlatformCommerceScope(ctx context.Context, provider, scope string) error {
	var owner string
	err := s.db.QueryRowContext(ctx, `INSERT INTO platform_commerce_scopes(provider_key,commerce_scope)
		VALUES($1,$2) ON CONFLICT (provider_key) DO UPDATE SET commerce_scope = EXCLUDED.commerce_scope
		WHERE platform_commerce_scopes.commerce_scope = EXCLUDED.commerce_scope RETURNING commerce_scope`, provider, scope).Scan(&owner)
	if IsMissing(err) {
		return errors.New("platform merchant scope does not match this database")
	}
	return err
}

// ValidatePlatformProducts checks currency, amount and the in-game reward for each purchase.
func ValidatePlatformProducts(products map[string]PlatformProduct) error {
	for key, product := range products {
		if !ValidKey(key, 64) || !validCurrency(product.Currency) || product.Amount <= 0 ||
			product.Gold < 0 || product.Gold > 1_000_000 || product.Item.Quantity < 0 || product.Item.Quantity > 1_000_000 ||
			product.Item.Quantity == 0 && product.Item.Key != "" || product.Item.Quantity > 0 && !ValidKey(product.Item.Key, 64) ||
			product.Gold == 0 && product.Item.Quantity == 0 {
			return ErrInvalid
		}
	}
	return nil
}

func validCurrency(value string) bool {
	return len(value) == 3 && strings.IndexFunc(value, func(r rune) bool { return r < 'A' || r > 'Z' }) == -1
}

func linkPlatformInTx(ctx context.Context, tx *sql.Tx, account, provider, external string) error {
	var previous string
	err := tx.QueryRowContext(ctx, `SELECT external_id FROM platform_identities WHERE provider_key = $1 AND account_id = $2`,
		provider, account).Scan(&previous)
	if err == nil {
		if previous != external {
			return ErrConflict
		}
		return nil
	}
	if !IsMissing(err) {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO platform_identities (provider_key, external_id, account_id, revision) VALUES ($1, $2, $3, $4)`,
		provider, external, account, rand.Text())
	return DuplicateRecord(err)
}

var errLastPlatformIdentity = &HTTPError{Status: http.StatusConflict, Code: "last_login_identity"}

// The caller holds the mutable account lock. An expected revision identifies
// the binding the operator inspected, including when the same ID was re-linked.
func unlinkPlatformInTx(ctx context.Context, tx *sql.Tx, account, provider, expected string) (int64, error) {
	var revision string
	err := tx.QueryRowContext(ctx, `SELECT revision FROM platform_identities WHERE provider_key = $1 AND account_id = $2`,
		provider, account).Scan(&revision)
	if expected != "" && (IsMissing(err) || err == nil && expected != revision) {
		return 0, ErrConflict
	}
	if IsMissing(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var alternate bool
	if err := tx.QueryRowContext(ctx, `SELECT guest OR (email <> '' AND octet_length(password_hash) = $3)
		OR EXISTS (SELECT 1 FROM platform_identities p WHERE p.account_id = accounts.id AND p.provider_key <> $2)
		FROM accounts WHERE id = $1`, account, provider, credentials.RecordSize).Scan(&alternate); err != nil {
		return 0, err
	}
	if !alternate {
		return 0, errLastPlatformIdentity
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM platform_identities WHERE provider_key = $1 AND account_id = $2`, provider, account); err != nil {
		return 0, err
	}
	return revokeGameSessions(ctx, tx, account, provider)
}

func (a *API) changeOwnPlatform(r *http.Request, user Identity, change func(*sql.Tx) error) error {
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	_, err = InTx(ctx, a.store, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, user.ID); err != nil {
			return struct{}{}, err
		}
		if err := lockAccessSession(ctx, tx, user, access); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, change(tx)
	})
	return err
}

func (s *Store) platformLogin(ctx context.Context, provider, external string) (Session, error) {
	var accountID string
	err := s.db.QueryRowContext(ctx, `SELECT account_id FROM platform_identities WHERE provider_key = $1 AND external_id = $2`,
		provider, external).Scan(&accountID)
	if IsMissing(err) {
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, err
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Session, error) {
		var account Account
		err := tx.QueryRowContext(ctx, `SELECT id, email, username, display_name, role, guest FROM accounts
			WHERE id = $1 AND deletion_requested_at IS NULL AND (banned_until IS NULL OR banned_until <= statement_timestamp()) FOR UPDATE`,
			accountID).Scan(&account.ID, &account.Email, &account.Username, &account.DisplayName, &account.Role, &account.Guest)
		if IsMissing(err) {
			return Session{}, ErrUnauthorized
		}
		if err != nil {
			return Session{}, err
		}
		var bound bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM platform_identities
			WHERE provider_key = $1 AND external_id = $2 AND account_id = $3)`, provider, external, accountID).Scan(&bound); err != nil {
			return Session{}, err
		}
		if !bound {
			return Session{}, ErrUnauthorized
		}
		return issueSession(ctx, tx, Identity{Account: account, SessionID: rand.Text(), Scope: "game"}, provider)
	})
}

func (s *Store) redeemPlatformPurchase(ctx context.Context, config PlatformConfig, purchase VerifiedPurchase, account, character string) (PlatformReceipt, error) {
	if _, isSubscription := config.Subscriptions[purchase.Product]; isSubscription {
		return PlatformReceipt{}, ErrForbidden
	}
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return PlatformReceipt{}, err
	}
	return InTx(ctx, s, func(tx *sql.Tx) (PlatformReceipt, error) {
		if err := lockPlatformOrder(ctx, tx, config.Key, purchase.Order); err != nil {
			return PlatformReceipt{}, err
		}
		if err := lockAccounts(ctx, tx, account); err != nil {
			return PlatformReceipt{}, err
		}
		if err := checkPlatformPurchaseOwner(ctx, tx, config.Key, account, purchase); err != nil {
			return PlatformReceipt{}, err
		}
		var reversed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM platform_purchase_reversals
			WHERE provider_key = $1 AND order_id = $2 UNION ALL SELECT 1 FROM platform_unfulfilled_reversals
			WHERE provider_key = $1 AND order_id = $2)`, config.Key, purchase.Order).Scan(&reversed); err != nil {
			return PlatformReceipt{}, err
		}
		if reversed {
			return PlatformReceipt{}, errPlatformOrderReversed
		}
		out := PlatformReceipt{Provider: config.Key, Order: purchase.Order}
		var previous, currency string
		var amount int64
		err := tx.QueryRowContext(ctx, `SELECT account_id, character_id, product_key, gold, item_key, quantity, amount, currency FROM platform_purchases
			WHERE provider_key = $1 AND order_id = $2 FOR UPDATE`, config.Key, purchase.Order).
			Scan(&previous, &out.Character, &out.Product, &out.Gold, &out.Item.Key, &out.Item.Quantity, &amount, &currency)
		if err == nil {
			if previous != account || out.Character != character || out.Product != purchase.Product ||
				amount != purchase.Amount || currency != purchase.Currency {
				return PlatformReceipt{}, ErrConflict
			}
			return out, nil
		}
		if !IsMissing(err) {
			return PlatformReceipt{}, err
		}
		product, found := config.Products[purchase.Product]
		if !found || purchase.Amount != product.Amount || purchase.Currency != product.Currency {
			return PlatformReceipt{}, ErrForbidden
		}
		out.Character, out.Product, out.Gold, out.Item = character, purchase.Product, product.Gold, product.Item
		if _, err := lockEconomyCharacters(ctx, tx, []string{character}); err != nil {
			return PlatformReceipt{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform_purchases
			(provider_key, order_id, account_id, character_id, product_key, gold, item_key, quantity, amount, currency, external_owner_hash)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`, out.Provider, out.Order, account, character, out.Product,
			out.Gold, out.Item.Key, out.Item.Quantity, purchase.Amount, purchase.Currency, identity.ProviderOwnerHash(purchase.ExternalAccountID)); err != nil {
			return PlatformReceipt{}, DuplicateRecord(err)
		}
		if out.Item.Quantity > 0 {
			if err := assets.AddItem(ctx, tx, character, out.Item); err != nil {
				return PlatformReceipt{}, err
			}
		}
		_, err = applyWalletAndRecord(ctx, tx, character, "purchase", out.Provider+"/"+out.Order, goldWalletDelta(out.Gold), out.Item)
		return out, err
	})
}

func checkPlatformPurchaseOwner(ctx context.Context, tx *sql.Tx, provider, account string, purchase VerifiedPurchase) error {
	if purchase.AccountID != "" {
		if purchase.AccountID != account || purchase.ExternalAccountID != "" {
			return ErrForbidden
		}
		return nil
	}
	if !ValidKey(purchase.ExternalAccountID, 96) {
		return ErrForbidden
	}
	var linked string
	err := tx.QueryRowContext(ctx, `SELECT external_id FROM platform_identities WHERE provider_key = $1 AND account_id = $2`,
		provider, account).Scan(&linked)
	if IsMissing(err) || err == nil && linked != purchase.ExternalAccountID {
		return ErrForbidden
	}
	return err
}

func (a *API) platformProof(w http.ResponseWriter, r *http.Request) (PlatformConfig, string, error) {
	config := a.platforms[r.PathValue("provider")]
	if config.IdentityVerifier == nil {
		return PlatformConfig{}, "", errPlatformUnavailable
	}
	var body struct {
		Ticket string `json:"ticket"`
	}
	if err := ReadJSON(w, r, &body); err != nil || len(body.Ticket) == 0 || len(body.Ticket) > 8192 {
		return PlatformConfig{}, "", ErrInvalid
	}
	external, err := config.IdentityVerifier.VerifyIdentity(r.Context(), body.Ticket)
	if err == nil && !ValidKey(external, 96) {
		err = ErrUnauthorized
	}
	return config, external, err
}

func (a *API) registerPlatformRoutes() {
	a.handle("POST /v1/platforms/{provider}/sessions", a.rateAuth(func(w http.ResponseWriter, r *http.Request) error {
		config, external, err := a.platformProof(w, r)
		if err != nil {
			return err
		}
		session, err := runSessionREST(a, r, "sessions.platform_login", OperationCaller{}, PlatformHookInput{config.Key},
			func(ctx context.Context, projected PlatformHookInput) (Session, error) {
				if projected.Provider != config.Key {
					return Session{}, ErrInvalid
				}
				return a.store.platformLogin(ctx, config.Key, external)
			})
		return Respond(w, session, err)
	}))
	a.Protect("PUT /v1/platforms/{provider}/identity", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		config, external, err := a.platformProof(w, r)
		if err != nil {
			return err
		}
		return emptyResponse(w, runGameRESTEmpty(a, r, user, "accounts.platform_link", PlatformHookInput{config.Key},
			func(ctx context.Context, projected PlatformHookInput) error {
				if projected.Provider != config.Key {
					return ErrInvalid
				}
				return a.changeOwnPlatform(r.WithContext(ctx), user, func(tx *sql.Tx) error {
					return linkPlatformInTx(ctx, tx, user.ID, config.Key, external)
				})
			}))
	})
	a.Protect("DELETE /v1/platforms/{provider}/identity", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		config := a.platforms[r.PathValue("provider")]
		if config.IdentityVerifier == nil {
			return errPlatformUnavailable
		}
		err := runGameRESTEmpty(a, r, user, "accounts.platform_unlink", PlatformHookInput{config.Key},
			func(ctx context.Context, projected PlatformHookInput) error {
				if projected.Provider != config.Key {
					return ErrInvalid
				}
				return a.changeOwnPlatform(r.WithContext(ctx), user, func(tx *sql.Tx) error {
					_, err := unlinkPlatformInTx(ctx, tx, user.ID, config.Key, "")
					return err
				})
			})
		if err == nil {
			a.expediteRoomAccessCleanup(r.Context(), user.ID)
		}
		return emptyResponse(w, err)
	})
	a.Protect("POST /v1/platforms/{provider}/purchases", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		config := a.platforms[r.PathValue("provider")]
		if config.PurchaseVerifier == nil {
			return errPlatformUnavailable
		}
		var input struct {
			Order     string `json:"order_id"`
			Character string `json:"character_id"`
		}
		if err := ReadJSON(w, r, &input); err != nil || !ValidKey(input.Order, 64) || !ValidKey(input.Character, 64) {
			return ErrInvalid
		}
		target := PlatformPurchaseHookInput{PlatformHookInput{config.Key}, input.Character}
		var receipt PlatformReceipt
		_, err := runGameREST(a, r, user, "purchases.redeem", target,
			func(ctx context.Context, projected PlatformPurchaseHookInput) (PlatformPurchaseHookView, error) {
				if projected != target {
					return PlatformPurchaseHookView{}, ErrInvalid
				}
				order, err := config.PurchaseVerifier.VerifyPurchase(ctx, input.Order)
				if err != nil {
					return PlatformPurchaseHookView{}, err
				}
				if order.Order != input.Order {
					return PlatformPurchaseHookView{}, ErrForbidden
				}
				receipt, err = a.store.redeemPlatformPurchase(ctx, config, order, user.ID, input.Character)
				return PlatformPurchaseHookView{receipt.Product, receipt.Gold, receipt.Item}, err
			})
		return Respond(w, receipt, err)
	})
}
