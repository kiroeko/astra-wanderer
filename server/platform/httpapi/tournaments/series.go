package tournaments

import (
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/rankings"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func seriesList(reads tournaments.Repository) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		limit, err := rankings.Limit(r, 50)
		if err != nil {
			return err
		}
		series, err := reads.ListSeries(r.Context(), r.URL.Query().Get("after"), limit)
		return httpjson.OK(w, series, err)
	}
}

func seriesInstances(reads tournaments.Repository) httpapi.AccountEndpoint {
	return func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		limit, err := rankings.Limit(r, 50)
		if err != nil {
			return err
		}
		var before *time.Time
		if raw := r.URL.Query().Get("before"); raw != "" {
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return httpjson.ErrInvalid
			}
			before = &parsed
		}
		page, err := reads.SeriesInstances(r.Context(), r.PathValue("key"), before, limit)
		return httpjson.OK(w, page, err)
	}
}
