package matchmaking

import (
	"context"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func RegisterOccupancy(player httpapi.Player, read func(context.Context) (matchmaking.OccupancyView, error),
	operation httpapi.GameOperation[httpapi.EmptyInput, matchmaking.OccupancyView]) error {
	if player == nil || read == nil {
		return errors.New("matchmaking occupancy requires player authentication and queue access")
	}
	player("GET /v1/matchmaking/queues", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		report, err := operation.Invoke(r.Context(), user, httpapi.EmptyInput{},
			func(ctx context.Context, _ httpapi.EmptyInput) (matchmaking.OccupancyView, error) { return read(ctx) })
		return httpjson.OK(w, report, err)
	})
	return nil
}

func RegisterOperatorQueues[Report any](operator httpapi.Operator, read func(context.Context) (Report, error),
	nodes func(context.Context) ([]directory.Node, error), forward func(http.ResponseWriter, *http.Request, string) (bool, error)) error {
	if operator == nil || read == nil || nodes == nil {
		return errors.New("matchmaking administration requires operator authentication, queue metrics and node discovery")
	}
	const path = "/v1/admin/matchmaking/queues"
	operator("GET "+path, "metrics.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		if forward != nil {
			if forwarded, err := forward(w, r, r.URL.Query().Get("node")); forwarded || err != nil {
				return err
			}
		}
		report, err := read(r.Context())
		return httpjson.OK(w, report, err)
	})
	operator("GET "+path+"/nodes", "metrics.read", func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		result, err := nodes(r.Context())
		return httpjson.OK(w, result, err)
	})
	return nil
}
