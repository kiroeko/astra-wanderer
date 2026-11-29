package economy

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func RegisterOperatorLedger(operator httpapi.Operator, service *economy.Administration) error {
	if operator == nil || service == nil {
		return errors.New("asset operations require operator authorization and ledger access")
	}
	operator("GET /v1/admin/accounts/{account}/ledger", "characters.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		query, limit, err := httpjson.KeysetPageQuery(r, "from", "until")
		if err != nil || !keys.Valid(r.PathValue("account"), 64) {
			return httpjson.ErrInvalid
		}
		from, err := httpjson.OptionalRFC3339(query.Get("from"))
		if err != nil {
			return err
		}
		until, err := httpjson.OptionalRFC3339(query.Get("until"))
		if err != nil {
			return err
		}
		page, err := service.AccountLedger(r.Context(), r.PathValue("account"), from, until, query.Get("after"), limit)
		return httpjson.OK(w, page, err)
	})
	const character = "/v1/admin/characters/{character}"
	operator("GET "+character+"/ledger", "characters.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		var before uint64
		if raw := r.URL.Query().Get("before"); raw != "" {
			var err error
			if before, err = strconv.ParseUint(raw, 10, 64); err != nil {
				return httpjson.ErrInvalid
			}
		}
		entries, err := service.CharacterLedger(r.Context(), r.PathValue("character"), before)
		return httpjson.OK(w, entries, err)
	})
	operator("POST "+character+"/grants", "characters.grant", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var input assets.Grant
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		access, err := httpapi.BearerHash(r)
		if err != nil {
			return err
		}
		receipt, err := service.Grant(r.Context(), actor, access, r.PathValue("character"), r.Header.Get("Idempotency-Key"), input)
		return httpjson.OK(w, receipt, err)
	})
	return nil
}

func RegisterLedgerAnnotations(operator httpapi.Operator, service *economy.Administration) error {
	if operator == nil || service == nil {
		return errors.New("ledger annotations require operator authorization and ledger access")
	}
	const path = "/v1/admin/characters/{character}/ledger/{ledger}/annotations"
	operator("GET "+path, "characters.read", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		query, limit, err := httpjson.KeysetPageQuery(r)
		if err != nil {
			return err
		}
		ledger, err := assets.ParseAnnotationID(r.PathValue("ledger"))
		if err != nil {
			return economy.AssetError(err)
		}
		page, err := service.LedgerAnnotations(r.Context(), actor, r.PathValue("character"), uint64(ledger), query.Get("after"), limit)
		return httpjson.OK(w, page, err)
	})
	operator("POST "+path, economy.AnnotationPermission, func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		ledger, err := assets.ParseAnnotationID(r.PathValue("ledger"))
		character, request := r.PathValue("character"), r.Header.Get("Idempotency-Key")
		if err != nil || !keys.Valid(character, 64) || !keys.Valid(request, 96) || r.URL.RawQuery != "" {
			return httpjson.ErrInvalid
		}
		var input struct {
			Metadata json.RawMessage `json:"metadata"`
			Reason   string          `json:"reason"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		access, err := httpapi.BearerHash(r)
		if err != nil {
			return err
		}
		annotation, err := service.Annotate(r.Context(), actor, access, character, uint64(ledger), request, input.Reason, input.Metadata)
		if err == nil {
			httpjson.Write(w, http.StatusCreated, annotation)
		}
		return err
	})
	return nil
}

func RegisterReconciliation(operator httpapi.Operator, service *economy.Administration, evidence assets.ReconciliationEvidence) error {
	if operator == nil || service == nil {
		return errors.New("asset reconciliation requires operator authorization and ledger access")
	}
	const character = "/v1/admin/characters/{character}/reconciliation"
	operator("GET "+character, "characters.read", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		if r.URL.RawQuery != "" {
			return httpjson.ErrInvalid
		}
		report, err := service.InspectCharacter(r.Context(), actor, r.PathValue("character"), evidence)
		return httpjson.OK(w, report, err)
	})
	operator("GET /v1/admin/accounts/{account}/reconciliation", "characters.read", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		if r.URL.RawQuery != "" {
			return httpjson.ErrInvalid
		}
		reports, err := service.InspectAccount(r.Context(), actor, r.PathValue("account"), evidence)
		return httpjson.OK(w, struct {
			Characters []assets.ReconciliationReport `json:"characters"`
		}{reports}, err)
	})
	operator("POST "+character, economy.ReconcilePermission, func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		if !keys.Valid(r.PathValue("character"), 64) || r.URL.RawQuery != "" {
			return httpjson.ErrInvalid
		}
		var input struct {
			Revision string `json:"revision"`
			Reason   string `json:"reason"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		access, err := httpapi.BearerHash(r)
		if err != nil {
			return err
		}
		result, err := service.Reconcile(r.Context(), actor, access, r.PathValue("character"), r.Header.Get("Idempotency-Key"),
			input.Revision, input.Reason, evidence)
		return httpjson.OK(w, result, err)
	})
	return nil
}
