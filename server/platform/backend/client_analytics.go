package backend

import (
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/analytics"
)

const (
	clientAnalyticsBodyBytes = 160 << 10
	clientAnalyticsUploads   = 2
)

func (a *API) registerClientAnalytics() {
	uploads := make(chan struct{}, clientAnalyticsUploads)
	a.handleWithin("POST /v1/analytics/events", 2*time.Second, func(w http.ResponseWriter, r *http.Request) error {
		select {
		case uploads <- struct{}{}:
			defer func() { <-uploads }()
		default:
			w.Header().Set("Retry-After", "1")
			return &HTTPError{Status: http.StatusTooManyRequests, Code: "analytics_busy", Message: "analytics intake is busy"}
		}
		user, err := a.authenticate(r, "game")
		if err != nil {
			return err
		}
		var batch struct {
			Events []analytics.ClientEvent `json:"events"`
		}
		if err := httpjson.ReadLimited(w, r, &batch, clientAnalyticsBodyBytes); err != nil {
			return err
		}
		for _, observation := range batch.Events {
			if reservedAnalyticsKind(observation.Kind) {
				return ErrInvalid
			}
		}
		err = analytics.IngestClientEvents(r.Context(), a.store.DB(), user.ID, batch.Events)
		if err != nil && r.Context().Err() != nil {
			return r.Context().Err()
		}
		return emptyResponse(w, err)
	})
}
