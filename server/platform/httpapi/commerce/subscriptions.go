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
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/subscriptions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func RegisterPlayerSubscriptions(player httpapi.Player, service *commerce.Subscriptions, providers []commerce.SubscriptionProvider) error {
	if player == nil || service == nil {
		return errors.New("subscriptions require player authentication and an agreement service")
	}
	catalog, err := subscriptionCatalog(providers)
	if err != nil {
		return err
	}
	player("GET /v1/subscriptions", subscriptionList(service, false))
	const path = "POST /v1/platforms/{provider}/subscriptions/{subscription}"
	for _, action := range []struct {
		suffix string
		run    func(context.Context, [32]byte, commerce.SubscriptionProvider, identity.Identity, string) (subscriptions.View, error)
	}{{"/sync", service.Sync}, {"/cancel", service.Cancel}} {
		player(path+action.suffix, func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
			provider, id, err := subscriptionPath(r)
			if err != nil {
				return err
			}
			access, err := httpapi.BearerHash(r)
			if err != nil {
				return err
			}
			view, err := action.run(r.Context(), access, catalog[provider], user, id)
			return httpjson.OK(w, view, err)
		})
	}
	return nil
}

func RegisterOperatorSubscriptions(operator httpapi.Operator, service *commerce.Subscriptions, providers []commerce.SubscriptionProvider,
	authorizeRead func(context.Context, identity.Identity) error) error {
	if operator == nil || service == nil || authorizeRead == nil {
		return errors.New("subscription operations require operator authorization and an agreement service")
	}
	catalog, err := subscriptionCatalog(providers)
	if err != nil {
		return err
	}
	const path = "/v1/admin/platform-subscriptions"
	const detailPath = path + "/{provider}/{subscription}"
	operator("GET "+path, "purchases.read", subscriptionList(service, true))
	operator("GET "+detailPath, "purchases.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		provider, id, err := subscriptionPath(r)
		if err != nil {
			return err
		}
		config := catalog[provider]
		config.Key = provider
		result, err := service.Detail(r.Context(), config, id)
		return httpjson.OK(w, result, err)
	})
	operator("POST "+detailPath+"/reconcile", commerce.ReconcilePermission, func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		provider, id, err := subscriptionPath(r)
		if err != nil {
			return err
		}
		if err := authorizeRead(r.Context(), actor); err != nil {
			return err
		}
		var input struct {
			Reason string `json:"reason"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		access, err := httpapi.BearerHash(r)
		if err != nil {
			return err
		}
		config := catalog[provider]
		config.Key = provider
		result, err := service.Reconcile(r.Context(), access, config, actor, id, r.Header.Get("Idempotency-Key"), input.Reason)
		return httpjson.OK(w, result, err)
	})
	return nil
}

func subscriptionCatalog(providers []commerce.SubscriptionProvider) (map[string]commerce.SubscriptionProvider, error) {
	catalog := make(map[string]commerce.SubscriptionProvider, len(providers))
	for _, provider := range providers {
		if _, exists := catalog[provider.Key]; exists || !keys.Valid(provider.Key, 24) || provider.AgreementProvider == nil {
			return nil, errors.New("invalid subscription provider")
		}
		for product, plan := range provider.Subscriptions {
			if !keys.Valid(product, 64) || !plan.Valid() {
				return nil, errors.New("invalid subscription plan")
			}
		}
		provider.Subscriptions = maps.Clone(provider.Subscriptions)
		catalog[provider.Key] = provider
	}
	return catalog, nil
}

func subscriptionPath(r *http.Request) (string, string, error) {
	provider, id := r.PathValue("provider"), r.PathValue("subscription")
	if !keys.Valid(provider, 24) || !keys.Valid(id, 64) || r.URL.RawQuery != "" {
		return "", "", httpjson.ErrInvalid
	}
	return provider, id, nil
}

func subscriptionList(service *commerce.Subscriptions, operator bool) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		fields := []string{"provider", "status"}
		if operator {
			fields = append(fields, "account_id")
		}
		query, limit, err := httpjson.KeysetPageQuery(r, fields...)
		if err != nil {
			return err
		}
		account := actor.ID
		if operator {
			account = query.Get("account_id")
		}
		filter := subscriptions.Filter{Provider: query.Get("provider"), Account: account, Status: subscriptions.State(query.Get("status"))}
		result, err := service.List(r.Context(), r.URL.Path, filter, query.Get("after"), limit)
		return httpjson.OK(w, result, err)
	}
}
