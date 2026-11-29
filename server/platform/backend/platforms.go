package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/gameaccess"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
)

var errPlatformUnavailable = commerce.ErrUnavailable

// PlatformIdentityVerifier checks a publisher-scoped credential and returns its external identity.
type PlatformIdentityVerifier interface {
	VerifyIdentity(context.Context, string) (string, error)
}

type PlatformPurchaseVerifier = commerce.PurchaseVerifier

type PlatformOrderVerifier = commerce.OrderVerifier
type PlatformRefundRequester = commerce.RefundRequester
type PlatformOrderState = commerce.OrderState
type VerifiedPlatformOrder = commerce.VerifiedOrder

const (
	PlatformOrderPaid        = commerce.OrderPaid
	PlatformOrderRefunded    = commerce.OrderRefunded
	PlatformOrderChargedBack = commerce.OrderChargedBack
)

type VerifiedPurchase = commerce.VerifiedPurchase
type PlatformProduct = commerce.Product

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

type PlatformReceipt = commerce.Receipt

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
		if err := config.Report.Validate(); err != nil {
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
	return commerce.ValidateProducts(products)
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
	return gameaccess.RevokeProviderGameSessionsTx(ctx, tx, account, provider)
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
		session, err := runSessionREST(a, r.Context(), "sessions.platform_login", OperationCaller{}, PlatformHookInput{config.Key},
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
}
