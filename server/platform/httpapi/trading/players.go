// Package trading mounts character trade routes.
package trading

import (
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/application/trading"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func RegisterPlayer(player httpapi.Player, market *trading.Market) error {
	if player == nil || market == nil {
		return errors.New("trading requires player authentication and a market")
	}
	player("GET /v1/characters/{character}/trades", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		trades, err := market.Trades(r.Context(), user.ID, r.PathValue("character"))
		if err != nil {
			return err
		}
		httpjson.Write(w, http.StatusOK, trades)
		return nil
	})
	player("POST /v1/characters/{character}/trades", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			Buyer string           `json:"buyer_id"`
			Item  assets.ItemStack `json:"item"`
			Price int64            `json:"price"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		offer, err := market.OfferTrade(r.Context(), user.ID, r.PathValue("character"), input.Buyer,
			r.Header.Get("Idempotency-Key"), input.Item, input.Price)
		if err != nil {
			return err
		}
		httpjson.Write(w, http.StatusCreated, offer)
		return nil
	})
	player("POST /v1/trades/{trade}/accept", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		offer, err := market.AcceptTrade(r.Context(), user.ID, r.PathValue("trade"))
		if err != nil {
			return err
		}
		httpjson.Write(w, http.StatusOK, offer)
		return nil
	})
	player("DELETE /v1/trades/{trade}", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		offer, err := market.CancelTrade(r.Context(), user.ID, r.PathValue("trade"))
		if err != nil {
			return err
		}
		httpjson.Write(w, http.StatusOK, offer)
		return nil
	})
	return nil
}
