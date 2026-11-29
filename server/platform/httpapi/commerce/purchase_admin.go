package commerce

import (
	"context"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func RegisterOperatorPurchases(operator httpapi.Operator, purchases *commerce.Purchases, providers []commerce.SettlementProvider,
	authorizeRead func(context.Context, identity.Identity) error) error {
	if operator == nil || purchases == nil || authorizeRead == nil {
		return errors.New("purchase operations require operator authorization and purchase settlement")
	}
	catalog := make(map[string]commerce.SettlementProvider, len(providers))
	for _, config := range providers {
		if _, exists := catalog[config.Key]; exists || !keys.Valid(config.Key, 24) || config.OrderVerifier == nil {
			return errors.New("invalid purchase settlement provider")
		}
		catalog[config.Key] = config
	}
	provider := func(key string) commerce.SettlementProvider {
		if config, exists := catalog[key]; exists {
			return config
		}
		return commerce.SettlementProvider{Key: key}
	}
	const path = "/v1/admin/platform-purchases"
	const orderPath = path + "/{provider}/{order}"
	operator("GET "+path, "purchases.read", purchaseList(purchases))
	operator("GET "+orderPath, "purchases.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		key, order, err := purchasePath(r)
		if err != nil {
			return err
		}
		detail, err := purchases.Detail(r.Context(), provider(key), order)
		return httpjson.OK(w, detail, err)
	})
	operator("POST "+orderPath+"/reconcile", commerce.ReconcilePermission, func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		command, err := readPurchaseCommand(w, r, actor, authorizeRead)
		if err != nil {
			return err
		}
		result, err := purchases.Reconcile(r.Context(), actor, command.access, command.provider, command.order,
			command.key, command.reason, provider(command.provider).OrderVerifier)
		return httpjson.OK(w, result, err)
	})
	operator("POST "+orderPath+"/refund", commerce.RefundPermission, func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		command, err := readPurchaseCommand(w, r, actor, authorizeRead)
		if err != nil {
			return err
		}
		result, err := purchases.RequestRefund(r.Context(), actor, command.access, provider(command.provider), command.order, command.key, command.reason)
		return httpjson.OK(w, result, err)
	})
	return nil
}

func purchasePath(r *http.Request) (string, string, error) {
	provider, order := r.PathValue("provider"), r.PathValue("order")
	if !keys.Valid(provider, 24) || !keys.Valid(order, 64) || r.URL.RawQuery != "" {
		return "", "", httpjson.ErrInvalid
	}
	return provider, order, nil
}

type purchaseCommand struct {
	provider, order, key, reason string
	access                       [32]byte
}

func readPurchaseCommand(w http.ResponseWriter, r *http.Request, actor identity.Identity,
	authorizeRead func(context.Context, identity.Identity) error) (purchaseCommand, error) {
	provider, order, err := purchasePath(r)
	if err != nil {
		return purchaseCommand{}, err
	}
	if err := authorizeRead(r.Context(), actor); err != nil {
		return purchaseCommand{}, err
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := httpjson.Read(w, r, &input); err != nil {
		return purchaseCommand{}, err
	}
	access, err := httpapi.BearerHash(r)
	return purchaseCommand{provider: provider, order: order, key: r.Header.Get("Idempotency-Key"), reason: input.Reason, access: access}, err
}
