// Package rooms mounts room discovery and admission for a selected host.
package rooms

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type Discovery struct {
	Search func(ctx context.Context, viewer string, query directory.SearchQuery) ([]directory.RoomView, error)
	Page   func(ctx context.Context, viewer string, query directory.SearchQuery, after string) (directory.RoomSearchPage, error)
	Lookup func(ctx context.Context, viewer string, ids []string) ([]directory.RoomView, error)
	Get    func(ctx context.Context, viewer, room string) (directory.RoomView, error)
}

type DiscoveryOperations struct {
	Search httpapi.GameOperation[RoomListHookInput, []directory.RoomView]
	Page   httpapi.GameOperation[RoomPageHookInput, directory.RoomSearchPage]
	Lookup httpapi.GameOperation[RoomLookupHookInput, []directory.RoomView]
	Get    httpapi.GameOperation[RoomTargetHookInput, directory.RoomView]
}

const MaxLookupIDs = 256

func RegisterDiscovery(player httpapi.Player, rooms Discovery, operations DiscoveryOperations) error {
	if player == nil || rooms.Search == nil || rooms.Page == nil || rooms.Lookup == nil || rooms.Get == nil {
		return errors.New("room discovery requires player authentication and room queries")
	}
	player("GET /v1/rooms", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		query, err := ReadSearchQuery(r.URL.Query())
		if err != nil {
			return err
		}
		input := RoomListHookInput{Mode: query.Mode, Sort: query.Sort, Labels: query.Labels, Limit: query.Limit,
			Offset: query.Offset, MinSeats: query.MinSeats, PublicOnly: query.PublicOnly}
		result, err := operations.Search.Invoke(r.Context(), user, input, func(ctx context.Context, projected RoomListHookInput) ([]directory.RoomView, error) {
			query, err := projected.query()
			if err != nil {
				return nil, err
			}
			query.PublicOnly = input.PublicOnly || query.PublicOnly
			viewer := user.ID
			if query.PublicOnly {
				viewer = ""
			}
			return rooms.Search(ctx, viewer, query)
		})
		return httpjson.OK(w, result, err)
	})
	player("GET /v1/rooms/page", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return httpjson.ErrInvalid
		}
		for key, value := range values {
			if len(value) != 1 || key != "mode" && key != "sort" && key != "limit" && key != "min_seats" &&
				key != "after" && !strings.HasPrefix(key, "label.") {
				return httpjson.ErrInvalid
			}
		}
		query, err := ReadSearchQuery(values)
		if err != nil {
			return err
		}
		input := RoomPageHookInput{Mode: query.Mode, Sort: query.Sort, Labels: query.Labels, Limit: query.Limit,
			MinSeats: query.MinSeats, After: values.Get("after")}
		result, err := operations.Page.Invoke(r.Context(), user, input, func(ctx context.Context, projected RoomPageHookInput) (directory.RoomSearchPage, error) {
			query, err := projected.query()
			if err != nil {
				return directory.RoomSearchPage{}, err
			}
			return rooms.Page(ctx, user.ID, query, projected.After)
		})
		return httpjson.OK(w, result, err)
	})
	player("POST /v1/rooms/lookup", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input RoomLookupHookInput
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		result, err := operations.Lookup.Invoke(r.Context(), user, input, func(ctx context.Context, projected RoomLookupHookInput) ([]directory.RoomView, error) {
			if len(projected.IDs) < 1 || len(projected.IDs) > MaxLookupIDs {
				return nil, httpjson.ErrInvalid
			}
			seen := make(map[string]bool, len(projected.IDs))
			ids := make([]string, 0, len(projected.IDs))
			for _, id := range projected.IDs {
				if !keys.Valid(id, 64) {
					return nil, httpjson.ErrInvalid
				}
				if !seen[id] {
					ids = append(ids, id)
					seen[id] = true
				}
			}
			return rooms.Lookup(ctx, user.ID, ids)
		})
		return httpjson.OK(w, result, err)
	})
	player("GET /v1/rooms/{room}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		target := RoomTargetHookInput{RoomID: r.PathValue("room")}
		result, err := operations.Get.Invoke(r.Context(), user, target, func(ctx context.Context, projected RoomTargetHookInput) (directory.RoomView, error) {
			if projected != target {
				return directory.RoomView{}, httpjson.ErrInvalid
			}
			return rooms.Get(ctx, user.ID, target.RoomID)
		})
		return httpjson.OK(w, result, err)
	})
	return nil
}

func RegisterModes(player httpapi.Player, modes func() []directory.ModeView) error {
	if player == nil || modes == nil {
		return errors.New("room modes require player authentication and a mode catalog")
	}
	player("GET /v1/modes", func(w http.ResponseWriter, _ *http.Request, _ identity.Identity) error {
		return httpjson.OK(w, modes(), nil)
	})
	return nil
}
