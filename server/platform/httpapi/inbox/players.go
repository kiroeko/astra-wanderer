// Package inbox mounts persistent player and operator notification routes.
package inbox

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type PlayerUseCases struct {
	List     func(context.Context, identity.Identity, uint64, bool) ([]domain.Notification, error)
	MarkRead func(context.Context, identity.Identity, uint64) error
	Delete   func(context.Context, identity.Identity, []uint64) error
}

func DirectPlayerUseCases(store domain.Repository) PlayerUseCases {
	return PlayerUseCases{
		List: func(ctx context.Context, user identity.Identity, after uint64, unread bool) ([]domain.Notification, error) {
			return store.List(ctx, user.ID, after, unread)
		},
		MarkRead: func(ctx context.Context, user identity.Identity, id uint64) error {
			return store.MarkRead(ctx, user.ID, id)
		},
		Delete: func(ctx context.Context, user identity.Identity, ids []uint64) error {
			return store.Delete(ctx, user.ID, ids)
		},
	}
}

func RegisterPlayer(player httpapi.Player, use PlayerUseCases) error {
	if player == nil || use.List == nil || use.MarkRead == nil || use.Delete == nil {
		return errors.New("player inbox requires authentication and each inbox use case")
	}
	player("GET /v1/social/notifications", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var after uint64
		if raw := r.URL.Query().Get("after"); raw != "" {
			var err error
			after, err = strconv.ParseUint(raw, 10, 64)
			if err != nil {
				return httpjson.ErrInvalid
			}
		}
		list, err := use.List(r.Context(), user, after, r.URL.Query().Get("unread") == "true")
		return httpjson.OK(w, list, err)
	})
	player("POST /v1/social/notifications/{id}/read", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
		if err != nil || id == 0 {
			return httpjson.ErrInvalid
		}
		return httpjson.NoContent(w, use.MarkRead(r.Context(), user, id))
	})
	player("DELETE /v1/social/notifications", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			IDs []uint64 `json:"ids"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		return httpjson.NoContent(w, use.Delete(r.Context(), user, input.IDs))
	})
	return nil
}
