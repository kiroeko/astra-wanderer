package commerce

import (
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func purchaseList(purchases *commerce.Purchases) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		query, limit, err := httpjson.KeysetPageQuery(r, "provider", "account_id", "order_id", "from", "until")
		if err != nil {
			return err
		}
		filter := commerce.PurchaseFilter{Provider: query.Get("provider"), Account: query.Get("account_id"), Order: query.Get("order_id")}
		if filter.From, err = httpjson.OptionalRFC3339(query.Get("from")); err != nil {
			return err
		}
		if filter.Until, err = httpjson.OptionalRFC3339(query.Get("until")); err != nil {
			return err
		}

		page, err := purchases.List(r.Context(), filter, query.Get("after"), limit)
		return httpjson.OK(w, page, err)
	}
}
