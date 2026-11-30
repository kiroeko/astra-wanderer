package backend

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/analytics"
)

const (
	clientAnalyticsBodyBytes    = 160 << 10
	clientAnalyticsReaders      = 16
	clientAnalyticsWriters      = 2
	clientAnalyticsReadTimeout  = 2 * time.Second
	clientAnalyticsWriteTimeout = 2 * time.Second
)

func (a *API) registerClientAnalytics() {
	readers := make(chan struct{}, clientAnalyticsReaders)
	writers := make(chan struct{}, clientAnalyticsWriters)
	a.handleWithin("POST /v1/analytics/events", clientAnalyticsReadTimeout+clientAnalyticsWriteTimeout, func(w http.ResponseWriter, r *http.Request) error {
		// A context deadline alone cannot interrupt a socket read. Set this
		// before auth so even an early response cannot drain a slow body for longer.
		controller := http.NewResponseController(w)
		if err := controller.SetReadDeadline(time.Now().Add(clientAnalyticsReadTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		user, err := a.authenticate(r, "game")
		if err != nil {
			return err
		}
		events, err := readClientAnalytics(w, r, readers)
		if err != nil {
			return err
		}
		_ = controller.SetReadDeadline(time.Time{})
		for _, observation := range events {
			if reservedAnalyticsKind(observation.Kind) {
				return ErrInvalid
			}
		}
		select {
		case writers <- struct{}{}:
			defer func() { <-writers }()
		default:
			return analyticsBusy(w)
		}
		ctx, cancel := context.WithTimeout(r.Context(), clientAnalyticsWriteTimeout)
		defer cancel()
		err = analytics.IngestClientEvents(ctx, a.store.DB(), user.ID, events)
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return emptyResponse(w, err)
	})
}

func readClientAnalytics(w http.ResponseWriter, r *http.Request, readers chan struct{}) ([]analytics.ClientEvent, error) {
	select {
	case readers <- struct{}{}:
		defer func() { <-readers }()
	default:
		if r.ProtoMajor == 1 {
			w.Header().Set("Connection", "close")
		}
		return nil, analyticsBusy(w)
	}
	var batch struct {
		Events []analytics.ClientEvent `json:"events"`
	}
	if err := httpjson.ReadLimited(w, r, &batch, clientAnalyticsBodyBytes); err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, &HTTPError{Status: http.StatusRequestTimeout, Code: "analytics_read_timeout", Message: "analytics request body timed out"}
		}
		return nil, err
	}
	return batch.Events, nil
}

func analyticsBusy(w http.ResponseWriter) error {
	w.Header().Set("Retry-After", "1")
	return &HTTPError{Status: http.StatusTooManyRequests, Code: "analytics_busy", Message: "analytics intake is busy"}
}
