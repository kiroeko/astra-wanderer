package commerce

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func RegisterOperatorReports(operator httpapi.Operator, reports *commerce.Reports, configured func(string) bool,
	authorizeRead func(context.Context, identity.Identity) error) error {
	if operator == nil || reports == nil || configured == nil || authorizeRead == nil {
		return errors.New("settlement report operations require authorization and report sources")
	}
	const root = "/v1/admin/platform-reconciliation"
	operator("GET "+root, "purchases.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		if r.URL.RawQuery != "" {
			return httpjson.ErrInvalid
		}
		sources, err := reports.Sources(r.Context())
		return httpjson.OK(w, map[string][]commerce.ReportSource{"providers": sources}, err)
	})
	operator("GET "+root+"/issues", "purchases.read", reportIssues(reports))
	operator("POST "+root+"/issues/{id}/retry", commerce.ReconcilePermission, retryReportIssue(reports, configured, authorizeRead))
	return nil
}

func reportIssues(reports *commerce.Reports) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		query := r.URL.Query()
		provider, state := query.Get("provider"), query.Get("status")
		limit, after := 50, int64(0)
		var err error
		for key, values := range query {
			switch key {
			case "provider", "status", "after", "limit":
				if len(values) != 1 {
					return httpjson.ErrInvalid
				}
			default:
				return httpjson.ErrInvalid
			}
		}
		if raw := query.Get("limit"); raw != "" {
			limit, err = strconv.Atoi(raw)
			if err != nil || limit < 1 || limit > 100 {
				return httpjson.ErrInvalid
			}
		}
		if raw := query.Get("after"); raw != "" {
			after, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || after < 1 {
				return httpjson.ErrInvalid
			}
		}

		result, err := reports.Issues(r.Context(), provider, state, after, limit)
		return httpjson.OK(w, result, err)
	}
}

func retryReportIssue(reports *commerce.Reports, configured func(string) bool,
	authorizeRead func(context.Context, identity.Identity) error) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		raw := r.PathValue("id")
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 || strconv.FormatInt(id, 10) != raw || r.URL.RawQuery != "" {
			return httpjson.ErrInvalid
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

		receipt, err := reports.Retry(r.Context(), actor, access, id, r.Header.Get("Idempotency-Key"), input.Reason, configured)
		return httpjson.OK(w, receipt, err)
	}
}
