package commerce

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

// AgreementProvider works with an account's linked provider identity
// and independently reports renewal status. Only payment evidence grants time.
type AgreementProvider interface {
	VerifySubscriptionAgreement(ctx context.Context, externalAccountID, subscriptionID string) (AgreementEvidence, error)
	CancelSubscriptionAgreement(ctx context.Context, externalAccountID, subscriptionID string) error
}

type AgreementEvidence = subscriptions.AgreementEvidence

type SubscriptionPage struct {
	Subscriptions []subscriptions.View `json:"subscriptions"`
	Next          string               `json:"next,omitempty"`
}

type SubscriptionDetail struct {
	subscriptions.View
	Payments                []subscriptions.Payment `json:"payments"`
	ReconciliationAvailable bool                    `json:"reconciliation_available,omitempty"`
}

var ErrCancellationPending = errors.New("platform subscription cancellation pending")

type SubscriptionProvider struct {
	Key               string
	AgreementProvider AgreementProvider
	Subscriptions     map[string]subscriptions.Plan
}

type Subscriptions struct {
	db *sql.DB
}

func NewSubscriptions(db *sql.DB) (*Subscriptions, error) {
	if db == nil {
		return nil, errors.New("platform subscriptions require PostgreSQL")
	}
	return &Subscriptions{db: db}, nil
}

func (s *Subscriptions) List(ctx context.Context, resource string, filter subscriptions.Filter, cursor string, limit int) (SubscriptionPage, error) {
	if limit < 1 || limit > 100 || filter.Provider != "" && !keys.Valid(filter.Provider, 24) ||
		filter.Account != "" && !keys.Valid(filter.Account, 64) || filter.Status != "" && !filter.Status.Valid() {
		return SubscriptionPage{}, postgres.ErrInvalid
	}
	scope := strings.Join([]string{"platform-subscriptions", resource, filter.Provider, filter.Account, string(filter.Status)}, "|")
	after, err := parseSubscriptionPosition(scope, cursor)
	if err != nil {
		return SubscriptionPage{}, err
	}
	entries, more, err := subscriptions.List(ctx, s.db, filter, after, limit)
	if err != nil {
		return SubscriptionPage{}, err
	}
	page := SubscriptionPage{Subscriptions: entries}
	if more {
		last := entries[len(entries)-1]
		payload := strings.Join([]string{last.CreatedAt.UTC().Format(time.RFC3339Nano), last.Provider, last.SubscriptionID}, "|")
		page.Next = keys.EncodeCursor(scope, hex.EncodeToString([]byte(payload)))
	}
	return page, nil
}

func parseSubscriptionPosition(scope, cursor string) (subscriptions.Position, error) {
	const maxBytes = 2 * (len("2006-01-02T15:04:05.999999999Z") + 24 + 64 + 2)
	encoded, ok := keys.DecodeCursor(scope, cursor, maxBytes)
	if !ok {
		return subscriptions.Position{}, postgres.ErrInvalid
	}
	if encoded == "" {
		return subscriptions.Position{}, nil
	}
	decoded, err := hex.DecodeString(encoded)
	if err != nil || hex.EncodeToString(decoded) != encoded {
		return subscriptions.Position{}, postgres.ErrInvalid
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) != 3 || !keys.Valid(parts[1], 24) || !keys.Valid(parts[2], 64) {
		return subscriptions.Position{}, postgres.ErrInvalid
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil || at.UTC().Format(time.RFC3339Nano) != parts[0] {
		return subscriptions.Position{}, postgres.ErrInvalid
	}
	return subscriptions.Position{CreatedAt: at, Provider: parts[1], Subscription: parts[2]}, nil
}

func (s *Subscriptions) Sync(ctx context.Context, access [32]byte, config SubscriptionProvider, actor identity.Identity, id string) (subscriptions.View, error) {
	proof, err := fetchPlatformAgreement(ctx, s.db, config, config.Key, id, actor.ID)
	if err != nil {
		return subscriptions.View{}, err
	}
	current, err := s.applyAgreement(ctx, access, config, actor, proof)
	return current, subscriptionHTTPError(err)
}

func (s *Subscriptions) applyAgreement(ctx context.Context, access [32]byte, config SubscriptionProvider, actor identity.Identity,
	proof AgreementEvidence) (subscriptions.View, error) {
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (subscriptions.View, error) {
		if err := lockAccount(ctx, tx, actor.ID); err != nil {
			return subscriptions.View{}, err
		}
		if err := identity.LockAccessSession(ctx, tx, actor, access); err != nil {
			return subscriptions.View{}, err
		}
		external, _, err := linkedSubscriptionExternal(ctx, tx, config.Key, proof.SubscriptionID, actor.ID)
		if err != nil {
			return subscriptions.View{}, err
		}
		if proof.ExternalAccountID != external {
			return subscriptions.View{}, identity.ErrForbidden
		}
		view, err := subscriptions.ApplyAgreementTx(ctx, tx, config.Key, config.Subscriptions[proof.Product], proof, actor.ID)
		return view, SubscriptionError(err)
	})
}

func (s *Subscriptions) Cancel(ctx context.Context, access [32]byte, config SubscriptionProvider, actor identity.Identity, id string) (subscriptions.View, error) {
	proof, err := fetchPlatformAgreement(ctx, s.db, config, config.Key, id, actor.ID)
	if err != nil {
		return subscriptions.View{}, err
	}
	current, err := s.applyAgreement(ctx, access, config, actor, proof)
	if err != nil {
		return subscriptions.View{}, subscriptionHTTPError(err)
	}
	if current.BillingStatus == subscriptions.AgreementCanceled {
		return current, nil
	}
	cancelErr := config.AgreementProvider.CancelSubscriptionAgreement(ctx, proof.ExternalAccountID, id)
	// Verify the provider's state after cancellation, including responses lost
	// after Steam accepted the request or another device canceled first.
	fresh, err := fetchPlatformAgreement(ctx, s.db, config, config.Key, id, actor.ID)
	if err != nil {
		if cancelErr != nil {
			return subscriptions.View{}, cancelErr
		}
		return subscriptions.View{}, err
	}
	if fresh.Status != subscriptions.AgreementCanceled {
		if cancelErr != nil {
			return subscriptions.View{}, cancelErr
		}
		return subscriptions.View{}, ErrCancellationPending
	}
	current, err = s.applyAgreement(ctx, access, config, actor, fresh)
	if err == nil && current.BillingStatus != subscriptions.AgreementCanceled {
		return subscriptions.View{}, ErrCancellationPending
	}
	return current, subscriptionHTTPError(err)
}

func (s *Subscriptions) Detail(ctx context.Context, config SubscriptionProvider, id string) (SubscriptionDetail, error) {
	provider := config.Key
	current, err := subscriptions.Read(ctx, s.db, provider, id)
	if postgres.IsMissing(err) {
		return SubscriptionDetail{}, postgres.ErrNotFound
	}
	if err != nil {
		return SubscriptionDetail{}, err
	}
	detail := SubscriptionDetail{View: current}
	if config.AgreementProvider != nil {
		_, _, err := linkedSubscriptionExternal(ctx, s.db, provider, id, current.AccountID)
		if err != nil && !errors.Is(err, subscriptions.ErrOwnerUnavailable) && !errors.Is(err, identity.ErrForbidden) {
			return SubscriptionDetail{}, err
		}
		detail.ReconciliationAvailable = err == nil
	}
	detail.Payments, err = subscriptions.RecentPayments(ctx, s.db, provider, id, 100)
	return detail, err
}

func (s *Subscriptions) Reconcile(ctx context.Context, access [32]byte, config SubscriptionProvider, actor identity.Identity, id, request, reason string) (subscriptions.View, error) {
	provider := config.Key
	current, err := staff.RecordChangeWithFingerprint(ctx, s.db, actor, ReconcilePermission,
		request, "reconcile_platform_subscription", provider+"/"+id, reason, nil, nil, nil,
		func(tx *sql.Tx) (subscriptions.View, error) {
			data, err := subscriptions.Read(ctx, tx, provider, id)
			if postgres.IsMissing(err) {
				return subscriptions.View{}, postgres.ErrNotFound
			}
			if err != nil {
				return subscriptions.View{}, err
			}
			proof, err := fetchPlatformAgreement(ctx, tx, config, provider, id, data.AccountID)
			if err != nil {
				return subscriptions.View{}, err
			}
			view, err := subscriptions.ApplyAgreementTx(ctx, tx, provider, config.Subscriptions[proof.Product], proof, data.AccountID)
			return view, SubscriptionError(err)
		}, func(tx *sql.Tx) error {
			if err := staff.RequireTx(ctx, tx, actor, "purchases.read"); err != nil {
				return err
			}
			return identity.LockAccessSession(ctx, tx, actor, access)
		})
	return current, subscriptionHTTPError(err)
}

func subscriptionHTTPError(err error) error {
	switch {
	case errors.Is(err, subscriptions.ErrOwnerUnavailable):
		return identity.ErrForbidden
	case errors.Is(err, subscriptions.ErrPlanUnavailable):
		return postgres.ErrNotFound
	default:
		return err
	}
}

func fetchPlatformAgreement(ctx context.Context, db economy.Reader, config SubscriptionProvider, provider, subscription, account string) (AgreementEvidence, error) {
	if config.AgreementProvider == nil {
		return AgreementEvidence{}, ErrUnavailable
	}
	external, product, err := linkedSubscriptionExternal(ctx, db, provider, subscription, account)
	if err != nil {
		return AgreementEvidence{}, subscriptionHTTPError(err)
	}
	return verifyPlatformAgreement(ctx, config.AgreementProvider, external, subscription, product)
}

func verifyPlatformAgreement(ctx context.Context, operator AgreementProvider, external, subscription, product string) (AgreementEvidence, error) {
	request, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	proof, err := operator.VerifySubscriptionAgreement(request, external, subscription)
	if err != nil {
		return AgreementEvidence{}, err
	}
	if proof.SubscriptionID != subscription || proof.AccountID != "" || proof.ExternalAccountID != external ||
		product != "" && proof.Product != product {
		return AgreementEvidence{}, identity.ErrForbidden
	}
	return proof, nil
}

func linkedSubscriptionExternal(ctx context.Context, db economy.Reader, provider, subscription, account string) (string, string, error) {
	external, product, err := subscriptions.LinkedExternal(ctx, db, provider, subscription, account)
	return external, product, SubscriptionError(err)
}

func (s *Subscriptions) Refresh(ctx context.Context, config SubscriptionProvider) error {
	if config.AgreementProvider == nil {
		return nil
	}
	return subscriptions.RefreshDueAgreement(ctx, s.db, config.Key,
		func(ctx context.Context, external, subscription, product string) error {
			proof, err := verifyPlatformAgreement(ctx, config.AgreementProvider, external, subscription, product)
			if err == nil {
				_, err = subscriptions.ApplyAgreement(ctx, s.db, config.Key, config.Subscriptions[product], proof)
			}
			return err
		})
}
func SubscriptionError(err error) error {
	switch {
	case errors.Is(err, subscriptions.ErrInvalid):
		return postgres.ErrInvalid
	case errors.Is(err, subscriptions.ErrConflict):
		return postgres.ErrConflict
	case errors.Is(err, subscriptions.ErrForbidden):
		return identity.ErrForbidden
	case errors.Is(err, subscriptions.ErrNotFound):
		return postgres.ErrNotFound
	default:
		return err
	}
}
