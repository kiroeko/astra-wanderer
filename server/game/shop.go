package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type ShopOffer struct {
	Key      string              `json:"key"`
	Name     string              `json:"name"`
	Currency string              `json:"currency"`
	Price    uint64              `json:"price,string"`
	Reward   assets.RewardBundle `json:"reward"`
	StartsAt *time.Time          `json:"starts_at,omitempty"`
	EndsAt   *time.Time          `json:"ends_at,omitempty"`
}

type ShopExchange struct {
	Offer       string          `json:"offer"`
	Currency    string          `json:"currency"`
	Price       uint64          `json:"price,string"`
	Delivery    assets.Delivery `json:"delivery"`
	ExchangedAt time.Time       `json:"exchanged_at"`
}

var (
	errShopClosed = &httpapi.HTTPError{Status: http.StatusConflict, Code: "shop_offer_closed", Message: "this offer is not available now"}
	errShopFunds  = &httpapi.HTTPError{Status: http.StatusConflict, Code: "shop_currency_missing", Message: "the account cannot afford this offer"}
)

func (start PlayerStart) WithShop(offers []ShopOffer) (PlayerStart, error) {
	if len(offers) > 512 {
		return PlayerStart{}, fmt.Errorf("too many shop offers")
	}
	seen := make(map[string]bool, len(offers))
	inventory := start.inventoryRules()
	for _, offer := range offers {
		if !keys.Valid(offer.Key, 64) || seen[offer.Key] || strings.TrimSpace(offer.Name) != offer.Name ||
			!utf8.ValidString(offer.Name) || offer.Name == "" || utf8.RuneCountInString(offer.Name) > 64 ||
			!assets.ValidCurrency(offer.Currency) || offer.Price == 0 || !offer.Reward.Valid() ||
			offer.StartsAt != nil && offer.StartsAt.IsZero() || offer.EndsAt != nil && offer.EndsAt.IsZero() ||
			offer.StartsAt != nil && offer.EndsAt != nil && !offer.StartsAt.Before(*offer.EndsAt) {
			return PlayerStart{}, fmt.Errorf("invalid shop offer %q", offer.Key)
		}
		for _, item := range offer.Reward.Items {
			definition := inventory.Definition(item.Key)
			if definition.GrantDisabled {
				return PlayerStart{}, fmt.Errorf("shop offer %q rewards unavailable item %q", offer.Key, item.Key)
			}
			if definition.Category == assets.Important {
				return PlayerStart{}, fmt.Errorf("shop offer %q rewards unique important item %q", offer.Key, item.Key)
			}
		}
		seen[offer.Key] = true
	}
	start.shop = cloneShopOffers(offers)
	return start, nil
}

func cloneShopOffers(offers []ShopOffer) []ShopOffer {
	result := slices.Clone(offers)
	for i := range result {
		offer := &result[i]
		offer.Reward.Items = slices.Clone(offer.Reward.Items)
		offer.Reward.Currencies = maps.Clone(offer.Reward.Currencies)
		if offer.StartsAt != nil {
			at := offer.StartsAt.UTC()
			offer.StartsAt = &at
		}
		if offer.EndsAt != nil {
			at := offer.EndsAt.UTC()
			offer.EndsAt = &at
		}
	}
	return result
}

func (offer ShopOffer) available(at time.Time) bool {
	return (offer.StartsAt == nil || !at.Before(*offer.StartsAt)) && (offer.EndsAt == nil || at.Before(*offer.EndsAt))
}

func (s *Service) registerShop(routes PlayerRoutes) {
	const base = "/v1/player-save/shop"
	routes.Protect("GET "+base, func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		at := time.Now().UTC()
		offers := make([]ShopOffer, 0)
		for _, offer := range s.shop {
			if offer.available(at) {
				offers = append(offers, offer)
			}
		}
		return httpjson.OK(w, offers, nil)
	})
	routes.Protect("POST "+base+"/{offer}/exchange", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		result, err := s.exchangeShopOffer(r.Context(), user, r.PathValue("offer"), r.Header.Get("Idempotency-Key"))
		return httpjson.OK(w, result, inventoryError(err))
	})
}

func (s *Service) exchangeShopOffer(ctx context.Context, user identity.Identity, key, request string) (ShopExchange, error) {
	if !keys.Valid(key, 64) || !keys.Valid(request, 96) {
		return ShopExchange{}, postgres.ErrInvalid
	}
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (ShopExchange, error) {
		writer, err := lockSessionBackpack(ctx, tx, user)
		if err != nil {
			return ShopExchange{}, err
		}
		var priorKey string
		var raw []byte
		err = tx.QueryRowContext(ctx, `SELECT offer_key,response FROM player_shop_exchanges
			WHERE account_id=$1 AND request_id=$2`, user.ID, request).Scan(&priorKey, &raw)
		if err == nil {
			if priorKey != key {
				return ShopExchange{}, postgres.ErrConflict
			}
			var prior ShopExchange
			err = json.Unmarshal(raw, &prior)
			return prior, err
		}
		if !postgres.IsMissing(err) {
			return ShopExchange{}, err
		}
		index := slices.IndexFunc(s.shop, func(offer ShopOffer) bool { return offer.Key == key })
		if index < 0 {
			return ShopExchange{}, postgres.ErrNotFound
		}
		offer := s.shop[index]
		var at time.Time
		if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&at); err != nil {
			return ShopExchange{}, err
		}
		if !offer.available(at) {
			return ShopExchange{}, errShopClosed
		}
		if _, spent, err := writer.DebitCurrency(ctx, "shop-cost", request, offer.Currency, offer.Price); err != nil || !spent {
			if err == nil {
				err = errShopFunds
			}
			return ShopExchange{}, err
		}
		delivery, err := writer.Deliver(ctx, assets.GoldCurrency, "shop", request, offer.Reward)
		if err != nil {
			return ShopExchange{}, err
		}
		result := ShopExchange{Offer: key, Currency: offer.Currency, Price: offer.Price, ExchangedAt: at.UTC(), Delivery: delivery}
		raw, err = json.Marshal(result)
		if err != nil {
			return ShopExchange{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO player_shop_exchanges (account_id,request_id,offer_key,response)
			VALUES ($1,$2,$3,$4)`, user.ID, request, key, raw)
		return result, err
	})
}
