package chat

import (
	"errors"
	"net/http"
	"net/url"

	chatapp "github.com/kiroeko/astra-wanderer/server/platform/application/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func RegisterOperator(operator httpapi.Operator, use *chatapp.Moderation) error {
	if operator == nil || use == nil {
		return errors.New("chat moderation requires operator authorization and moderation use cases")
	}
	operator("GET /v1/admin/chat", "chat.read", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		params, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return httpjson.ErrInvalid
		}
		for key, values := range params {
			if len(values) != 1 {
				return httpjson.ErrInvalid
			}
			switch key {
			case "scope", "channel", "sender_id", "before", "after", "limit":
			default:
				return httpjson.ErrInvalid
			}
		}
		page, err := use.History(r.Context(), actor, chatapp.HistoryQuery{
			Scope: params.Get("scope"), Channel: params.Get("channel"), Sender: params.Get("sender_id"),
			Before: params.Get("before"), After: params.Get("after"), Limit: params.Get("limit"),
		})
		return httpjson.OK(w, page, err)
	})
	operator("POST /v1/admin/chat/removals", "chat.delete", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var input chatapp.RemovalInput
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		receipt, err := use.Remove(r.Context(), actor, r.Header.Get("Idempotency-Key"), input)
		return httpjson.OK(w, receipt, err)
	})
	return nil
}
