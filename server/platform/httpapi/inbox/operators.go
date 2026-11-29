package inbox

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type OperatorUseCases interface {
	OperatorList(context.Context, string, int64, int) (domain.OperatorPage, error)
	OperatorGet(context.Context, int64) (domain.OperatorNotice, error)
	DeleteNotice(context.Context, identity.Identity, int64, string) error
}

func RegisterOperator(operator httpapi.Operator, use OperatorUseCases) error {
	if operator == nil || use == nil {
		return errors.New("inbox moderation requires operator authorization and inbox use cases")
	}
	const base = "/v1/admin/notifications"
	operator("GET "+base, "notifications.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return httpjson.ErrInvalid
		}
		for key, values := range query {
			if len(values) != 1 || key != "account_id" && key != "before" && key != "limit" {
				return httpjson.ErrInvalid
			}
		}
		account := query.Get("account_id")
		if account != "" && !keys.Valid(account, 64) {
			return httpjson.ErrInvalid
		}
		var before int64
		if query.Has("before") {
			before, err = httpjson.PositiveInt64(query.Get("before"))
			if err != nil {
				return err
			}
		}
		limit := 32
		if query.Has("limit") {
			limit, err = strconv.Atoi(query.Get("limit"))
			if err != nil || limit < 1 || limit > 100 {
				return httpjson.ErrInvalid
			}
		}
		page, err := use.OperatorList(r.Context(), account, before, limit)
		return httpjson.OK(w, page, err)
	})
	operator("GET "+base+"/{id}", "notifications.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		id, err := httpjson.PositiveInt64(r.PathValue("id"))
		if err != nil {
			return err
		}
		record, err := use.OperatorGet(r.Context(), id)
		return httpjson.OK(w, record, err)
	})
	operator("DELETE "+base+"/{id}", "notifications.delete", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		id, err := httpjson.PositiveInt64(r.PathValue("id"))
		if err != nil {
			return err
		}
		var input struct {
			Reason string `json:"reason"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		reason := strings.TrimSpace(input.Reason)
		if !staff.ValidReason(reason) {
			return httpjson.ErrInvalid
		}
		return httpjson.NoContent(w, use.DeleteNotice(r.Context(), actor, id, reason))
	})
	return nil
}
