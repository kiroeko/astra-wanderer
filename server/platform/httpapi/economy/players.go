// Package economy mounts player access to balances and result receipts.
package economy

import (
	"context"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func RegisterInventory(player httpapi.Player, load func(context.Context, string, string) (economy.Inventory, error)) error {
	if player == nil || load == nil {
		return errors.New("inventory requires player authentication and an inventory query")
	}
	player("GET /v1/characters/{character}/inventory", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		inventory, err := load(r.Context(), user.ID, r.PathValue("character"))
		if err != nil {
			return err
		}
		httpjson.Write(w, http.StatusOK, inventory)
		return nil
	})
	return nil
}

func RegisterRewards(player httpapi.Player, load func(context.Context, string, string) ([]economy.RewardReceipt, error)) error {
	if player == nil || load == nil {
		return errors.New("rewards require player authentication and a result receipt query")
	}
	player("GET /v1/characters/{character}/rewards", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		rewards, err := load(r.Context(), user.ID, r.PathValue("character"))
		if err != nil {
			return err
		}
		httpjson.Write(w, http.StatusOK, rewards)
		return nil
	})
	return nil
}
