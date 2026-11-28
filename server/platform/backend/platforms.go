package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"strings"
)

var errPlatformUnavailable = errors.New("platform verification unavailable")

// PlatformVerifier authenticates publisher-scoped credentials on a trusted server.
type PlatformVerifier interface {
	VerifyIdentity(context.Context, string) (string, error)
	VerifyPurchase(context.Context, string) (VerifiedPurchase, error)
}

type VerifiedPurchase struct {
	Order, Account, Product, Currency string
	Amount                            int64
}

type PlatformProduct struct {
	Currency string    `json:"currency"`
	Amount   int64     `json:"amount"`
	Gold     int64     `json:"gold"`
	Item     ItemStack `json:"item"`
}

type PlatformConfig struct {
	Key      string
	Verifier PlatformVerifier
	Products map[string]PlatformProduct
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
	a.platforms = make(map[string]PlatformConfig, len(configs))
	for _, config := range configs {
		if _, exists := a.platforms[config.Key]; exists || !ValidKey(config.Key, 24) || config.Verifier == nil {
			return ErrInvalid
		}
		if err := ValidatePlatformProducts(config.Products); err != nil {
			return err
		}
		config.Products = maps.Clone(config.Products)
		a.platforms[config.Key] = config
	}
	return nil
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

func (s *Store) linkPlatform(ctx context.Context, account, provider, external string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return struct{}{}, err
		}
		var previous string
		err := tx.QueryRowContext(ctx, `SELECT external_id FROM platform_identities WHERE provider_key = ? AND account_id = ?`,
			provider, account).Scan(&previous)
		if err == nil {
			if previous != external {
				return struct{}{}, ErrConflict
			}
			return struct{}{}, nil
		}
		if !IsMissing(err) {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO platform_identities (provider_key, external_id, account_id) VALUES (?, ?, ?)`,
			provider, external, account)
		return struct{}{}, DuplicateRecord(err)
	})
	return err
}

func (s *Store) unlinkPlatform(ctx context.Context, account, provider string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM platform_identities WHERE provider_key = ? AND account_id = ?`, provider, account); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = UTC_TIMESTAMP(6)
			WHERE account_id = ? AND platform_key = ? AND revoked_at IS NULL`, account, provider)
		return struct{}{}, err
	})
	return err
}

func (s *Store) platformLogin(ctx context.Context, provider, external string) (Session, error) {
	var accountID string
	err := s.db.QueryRowContext(ctx, `SELECT account_id FROM platform_identities WHERE provider_key = ? AND external_id = ?`,
		provider, external).Scan(&accountID)
	if IsMissing(err) {
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, err
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Session, error) {
		var account Account
		err := tx.QueryRowContext(ctx, `SELECT id, email, display_name, role FROM accounts
			WHERE id = ? AND (banned_until IS NULL OR banned_until <= UTC_TIMESTAMP(6)) FOR UPDATE`,
			accountID).Scan(&account.ID, &account.Email, &account.DisplayName, &account.Role)
		if IsMissing(err) {
			return Session{}, ErrUnauthorized
		}
		if err != nil {
			return Session{}, err
		}
		var bound bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM platform_identities
			WHERE provider_key = ? AND external_id = ? AND account_id = ?)`, provider, external, accountID).Scan(&bound); err != nil {
			return Session{}, err
		}
		if !bound {
			return Session{}, ErrUnauthorized
		}
		session, access, refresh := newSession(Identity{Account: account, SessionID: rand.Text(), Scope: "game"})
		_, err = tx.ExecContext(ctx, `INSERT INTO auth_sessions
			(id, account_id, scope, platform_key, access_hash, refresh_hash, access_expires, refresh_expires)
			VALUES (?, ?, 'game', ?, ?, ?, ?, ?)`, session.SessionID, account.ID, provider, access[:], refresh[:], session.AccessExpires, session.RefreshExpires)
		return session, err
	})
}

func (s *Store) redeemPlatformPurchase(ctx context.Context, config PlatformConfig, purchase VerifiedPurchase, account, character string) (PlatformReceipt, error) {
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return PlatformReceipt{}, err
	}
	return InTx(ctx, s, func(tx *sql.Tx) (PlatformReceipt, error) {
		if err := lockAccounts(ctx, tx, account); err != nil {
			return PlatformReceipt{}, err
		}
		var external string
		err := tx.QueryRowContext(ctx, `SELECT external_id FROM platform_identities WHERE provider_key = ? AND account_id = ?`,
			config.Key, account).Scan(&external)
		if IsMissing(err) || err == nil && external != purchase.Account {
			return PlatformReceipt{}, ErrForbidden
		}
		if err != nil {
			return PlatformReceipt{}, err
		}
		out := PlatformReceipt{Provider: config.Key, Order: purchase.Order}
		var previous, currency string
		var amount int64
		err = tx.QueryRowContext(ctx, `SELECT account_id, character_id, product_key, gold, item_key, quantity, amount, currency FROM platform_purchases
			WHERE provider_key = ? AND order_id = ? FOR UPDATE`, config.Key, purchase.Order).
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
			(provider_key, order_id, account_id, character_id, product_key, gold, item_key, quantity, amount, currency)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, out.Provider, out.Order, account, character, out.Product,
			out.Gold, out.Item.Key, out.Item.Quantity, purchase.Amount, purchase.Currency); err != nil {
			return PlatformReceipt{}, DuplicateRecord(err)
		}
		if err := addGold(ctx, tx, character, out.Gold); err != nil {
			return PlatformReceipt{}, err
		}
		if out.Item.Quantity > 0 {
			if err := AddItem(ctx, tx, character, out.Item); err != nil {
				return PlatformReceipt{}, err
			}
		}
		return out, RecordAssets(ctx, tx, character, "purchase", out.Provider+"/"+out.Order, out.Gold, out.Item)
	})
}

func (a *API) platformProof(w http.ResponseWriter, r *http.Request) (PlatformConfig, string, error) {
	config, exists := a.platforms[r.PathValue("provider")]
	if !exists {
		return PlatformConfig{}, "", errPlatformUnavailable
	}
	var body struct {
		Ticket string `json:"ticket"`
	}
	if err := ReadJSON(w, r, &body); err != nil || len(body.Ticket) == 0 || len(body.Ticket) > 8192 {
		return PlatformConfig{}, "", ErrInvalid
	}
	external, err := config.Verifier.VerifyIdentity(r.Context(), body.Ticket)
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
		session, err := a.store.platformLogin(r.Context(), config.Key, external)
		return Respond(w, session, err)
	}))
	a.Protect("PUT /v1/platforms/{provider}/identity", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		config, external, err := a.platformProof(w, r)
		if err != nil {
			return err
		}
		return emptyResponse(w, a.store.linkPlatform(r.Context(), user.ID, config.Key, external))
	})
	a.Protect("DELETE /v1/platforms/{provider}/identity", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		config, exists := a.platforms[r.PathValue("provider")]
		if !exists {
			return errPlatformUnavailable
		}
		return emptyResponse(w, a.store.unlinkPlatform(r.Context(), user.ID, config.Key))
	})
	a.Protect("POST /v1/platforms/{provider}/purchases", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		config, exists := a.platforms[r.PathValue("provider")]
		if !exists || len(config.Products) == 0 {
			return errPlatformUnavailable
		}
		var input struct {
			Order     string `json:"order_id"`
			Character string `json:"character_id"`
		}
		if err := ReadJSON(w, r, &input); err != nil || !ValidKey(input.Order, 64) || !ValidKey(input.Character, 64) {
			return ErrInvalid
		}
		order, err := config.Verifier.VerifyPurchase(r.Context(), input.Order)
		if err != nil {
			return err
		}
		if order.Order != input.Order || !ValidKey(order.Account, 96) {
			return ErrForbidden
		}
		receipt, err := a.store.redeemPlatformPurchase(r.Context(), config, order, user.ID, input.Character)
		return Respond(w, receipt, err)
	})
}
