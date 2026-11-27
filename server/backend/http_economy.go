package backend

import "net/http"

func (a *API) registerEconomyRoutes() {
	a.protect("GET /v1/characters/{character}/inventory", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		inventory, err := a.store.Inventory(r.Context(), user.ID, r.PathValue("character"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, inventory)
		return nil
	})
	a.protect("GET /v1/characters/{character}/rewards", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		rewards, err := a.store.BattleRewards(r.Context(), user.ID, r.PathValue("character"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, rewards)
		return nil
	})
	a.protect("GET /v1/characters/{character}/trades", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		trades, err := a.store.Trades(r.Context(), user.ID, r.PathValue("character"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, trades)
		return nil
	})
	a.protect("POST /v1/characters/{character}/trades", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Buyer string    `json:"buyer_id"`
			Item  ItemStack `json:"item"`
			Price int64     `json:"price"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		offer, err := a.store.OfferTrade(r.Context(), user.ID, r.PathValue("character"), input.Buyer,
			r.Header.Get("Idempotency-Key"), input.Item, input.Price)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, offer)
		return nil
	})
	a.protect("POST /v1/trades/{trade}/accept", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		offer, err := a.store.AcceptTrade(r.Context(), user.ID, r.PathValue("trade"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, offer)
		return nil
	})
	a.protect("DELETE /v1/trades/{trade}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		offer, err := a.store.CancelTrade(r.Context(), user.ID, r.PathValue("trade"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, offer)
		return nil
	})
}
