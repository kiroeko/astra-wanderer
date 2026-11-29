// Package scoreboards mounts the scoreboard HTTP surface on a standard mux.
package scoreboards

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	app "github.com/kiroeko/astra-wanderer/server/platform/application/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type Endpoint func(http.ResponseWriter, *http.Request) error
type Protect func(pattern string, endpoint Endpoint) http.Handler

// RegisterScoreboardRoutes mounts the player scoreboard routes. protect applies
// the host's player authentication and error handling to each endpoint.
func RegisterScoreboardRoutes(mux *http.ServeMux, protect Protect, queries app.Queries) {
	register := func(pattern string, handle Endpoint) { mux.Handle(pattern, protect(pattern, handle)) }
	register("GET /v1/scoreboards", func(w http.ResponseWriter, r *http.Request) error {
		limit, err := queryLimit(r, 32)
		if err != nil {
			return err
		}
		page, err := queries.Directory(r.Context(), app.PageRequest{Cursor: r.URL.Query().Get("after"), Limit: limit})
		return httpjson.OK(w, page, err)
	})
	register("GET /v1/scoreboards/{board}", func(w http.ResponseWriter, r *http.Request) error {
		limit, err := queryLimit(r, 20)
		if err != nil {
			return err
		}
		window, err := queryWindow(r)
		if err != nil {
			return err
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query["from_rank"]) > 0 && (len(query["after"]) > 1 || len(query["window"]) > 1 || len(query["limit"]) > 1) {
			return domain.ErrInvalid
		}
		after := query.Get("after")
		rank, err := parseRank(query["from_rank"], after)
		if err != nil {
			return err
		}
		page, err := queries.Entries(r.Context(), app.EntriesRequest{
			Board: r.PathValue("board"), Window: window, FromRank: rank, PageRequest: app.PageRequest{Cursor: after, Limit: limit},
		})
		return httpjson.OK(w, page, err)
	})
	register("POST /v1/scoreboards/{board}/lookup", func(w http.ResponseWriter, r *http.Request) error {
		window, err := queryWindow(r)
		if err != nil {
			return err
		}
		var input struct {
			Participants []string `json:"participant_ids"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		page, err := queries.Lookup(r.Context(), r.PathValue("board"), window, input.Participants)
		return httpjson.OK(w, page, err)
	})
	register("GET /v1/scoreboards/{board}/around/{participant}", func(w http.ResponseWriter, r *http.Request) error {
		limit, err := queryLimit(r, 11)
		if err != nil {
			return err
		}
		window, err := queryWindow(r)
		if err != nil {
			return err
		}
		page, err := queries.Around(r.Context(), r.PathValue("board"), r.PathValue("participant"), window, limit)
		return httpjson.OK(w, page, err)
	})
	register("GET /v1/scoreboards/{board}/windows", func(w http.ResponseWriter, r *http.Request) error {
		limit, err := queryLimit(r, 20)
		if err != nil {
			return err
		}
		before, err := beforeWindow(r)
		if err != nil {
			return err
		}
		page, err := queries.Windows(r.Context(), r.PathValue("board"), before, limit)
		return httpjson.OK(w, page, err)
	})
}

// RequirePlayer supplies a minimal protected route wrapper for standalone
// apps. Authentication can inspect credentials from any identity system.
func RequirePlayer(authenticate func(*http.Request) error) Protect {
	return func(_ string, endpoint Endpoint) http.Handler {
		return standalone(func(w http.ResponseWriter, r *http.Request) error {
			if err := authenticate(r); err != nil {
				return err
			}
			return endpoint(w, r)
		})
	}
}

func standalone(endpoint Endpoint) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := endpoint(w, r.WithContext(ctx)); err != nil {
			writeError(w, err)
		}
	})
}

func writeError(w http.ResponseWriter, err error) {
	status, code, message := http.StatusInternalServerError, "internal", "server could not complete the request"
	switch {
	case errors.Is(err, domain.ErrInvalid), errors.Is(err, httpjson.ErrInvalid), errors.Is(err, staff.ErrInvalid):
		status, code, message = http.StatusBadRequest, "invalid", err.Error()
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, staff.ErrNotFound):
		status, code, message = http.StatusNotFound, "not_found", err.Error()
	case errors.Is(err, domain.ErrConflict), errors.Is(err, staff.ErrConflict):
		status, code, message = http.StatusConflict, "conflict", err.Error()
	case errors.Is(err, identity.ErrUnauthorized):
		status, code, message = http.StatusUnauthorized, "unauthorized", err.Error()
	case errors.Is(err, identity.ErrForbidden):
		status, code, message = http.StatusForbidden, "forbidden", err.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		status, code, message = http.StatusServiceUnavailable, "timeout", err.Error()
	}
	httpjson.Write(w, status, map[string]string{"code": code, "message": message})
}

const maxPublicStartRank = 10_000

func parseRank(values []string, after string) (int64, error) {
	if len(values) == 0 {
		return 0, nil
	}
	if len(values) != 1 || after != "" {
		return 0, domain.ErrInvalid
	}
	rank, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || rank < 1 || rank > maxPublicStartRank {
		return 0, domain.ErrInvalid
	}
	return rank, nil
}

func queryWindow(r *http.Request) (*uint64, error) {
	if raw := r.URL.Query().Get("window"); raw != "" {
		window, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return nil, domain.ErrInvalid
		}
		return &window, nil
	}
	return nil, nil
}

func beforeWindow(r *http.Request) (uint64, error) {
	if raw := r.URL.Query().Get("before"); raw != "" {
		before, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return 0, domain.ErrInvalid
		}
		return before, nil
	}
	return 0, nil
}

func queryLimit(r *http.Request, fallback int) (int, error) {
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			return 0, domain.ErrInvalid
		}
		return limit, nil
	}
	return fallback, nil
}
