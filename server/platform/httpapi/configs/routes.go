// Package configs mounts gameplay configuration and operator releases.
package configs

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	domain "github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

func RegisterPlayer(player httpapi.Player, store *domain.Repository) error {
	if player == nil || store == nil {
		return errors.New("config queries require player authentication and a config repository")
	}
	player("GET /v1/configs", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		limit := domain.MaxPageSize
		if value := r.URL.Query().Get("limit"); value != "" {
			var err error
			limit, err = strconv.Atoi(value)
			if err != nil {
				return httpjson.ErrInvalid
			}
		}
		page, err := store.List(r.Context(), user.ID, r.URL.Query().Get("after"), limit)
		return httpjson.OK(w, page, err)
	})
	player("GET /v1/configs/{key}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		release, err := store.Read(r.Context(), user.ID, r.PathValue("key"))
		return httpjson.OK(w, release, err)
	})
	return nil
}

type Publisher interface {
	Publish(context.Context, identity.Identity, string, domain.Publication) (domain.Release, error)
	Reset(context.Context, identity.Identity, string, string) (domain.Release, error)
}

func RegisterOperator(operator httpapi.Operator, store *domain.Repository, publisher Publisher) error {
	if operator == nil || store == nil || publisher == nil {
		return errors.New("config administration requires operator authorization, a config repository and a publisher")
	}
	operator("GET /v1/admin/configs", "configs.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		releases, err := store.History(r.Context())
		return httpjson.OK(w, releases, err)
	})
	operator("GET /v1/admin/config-definitions", "configs.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		definitions, err := store.Definitions(r.Context())
		return httpjson.OK(w, definitions, err)
	})
	operator("POST /v1/admin/configs", "configs.write", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		var input domain.Publication
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		release, err := publisher.Publish(r.Context(), actor, r.Header.Get("Idempotency-Key"), input)
		return httpjson.OK(w, release, err)
	})
	operator("DELETE /v1/admin/configs/{key}", "configs.write", func(w http.ResponseWriter, r *http.Request, actor identity.Identity) error {
		release, err := publisher.Reset(r.Context(), actor, r.Header.Get("Idempotency-Key"), r.PathValue("key"))
		return httpjson.OK(w, release, err)
	})
	return nil
}
