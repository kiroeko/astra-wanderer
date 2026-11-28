package backend

import (
	"errors"
	"net/http"
	"slices"
)

const operatorAnalyticsPermission = "analytics.read"

func (a *API) registerOperatorAnalytics() {
	a.operator("GET /v1/admin/analytics", operatorAnalyticsPermission, a.operatorAnalytics)
}

func (a *API) operatorAnalytics(w http.ResponseWriter, r *http.Request, actor Identity) error {
	query, limit, err := keysetPageQuery(r, "kind", "mode", "room")
	if err != nil {
		return err
	}
	page, err := a.store.ReadAnalytics(r.Context(), AnalyticsQuery{
		Kind: query.Get("kind"), Mode: query.Get("mode"), Room: query.Get("room"), After: query.Get("after"), Limit: limit,
	})
	if err != nil {
		return err
	}
	if slices.ContainsFunc(page.Events, func(event AnalyticsRecord) bool { return event.Account != "" }) {
		err := a.authorizeOperator(r.Context(), actor, "accounts.read")
		if errors.Is(err, ErrForbidden) {
			for i := range page.Events {
				page.Events[i].Account = ""
			}
		} else if err != nil {
			return err
		}
	}
	return Respond(w, page, nil)
}
