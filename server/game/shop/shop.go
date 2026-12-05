package shop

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

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type Offer struct {
	Key      string              `json:"key"`
	Name     string              `json:"name"`
	Currency string              `json:"currency"`
	Price    uint64              `json:"price,string"`
	Reward   assets.RewardBundle `json:"reward"`
	StartsAt *time.Time          `json:"starts_at,omitempty"`
	EndsAt   *time.Time          `json:"ends_at,omitempty"`
}

type Exchange struct {
	Offer       string          `json:"offer"`
	Currency    string          `json:"currency"`
	Price       uint64          `json:"price,string"`
	Delivery    assets.Delivery `json:"delivery"`
	ExchangedAt time.Time       `json:"exchanged_at"`
}

var (
	ErrClosed = &httpapi.HTTPError{Status: http.StatusConflict, Code: "shop_offer_closed", Message: "this offer is not available now"}
	ErrFunds  = &httpapi.HTTPError{Status: http.StatusConflict, Code: "shop_currency_missing", Message: "the account cannot afford this offer"}
)

type Catalog struct {
	offers []Offer
}

func Resolve(offers []Offer, inventory assets.InventoryRules) (Catalog, error) {
	if len(offers) > 512 {
		return Catalog{}, fmt.Errorf("too many shop offers")
	}
	seen := make(map[string]bool, len(offers))
	for _, offer := range offers {
		if !keys.Valid(offer.Key, 64) || seen[offer.Key] || strings.TrimSpace(offer.Name) != offer.Name ||
			!utf8.ValidString(offer.Name) || offer.Name == "" || utf8.RuneCountInString(offer.Name) > 64 ||
			!assets.ValidCurrency(offer.Currency) || offer.Price == 0 ||
			offer.StartsAt != nil && offer.StartsAt.IsZero() || offer.EndsAt != nil && offer.EndsAt.IsZero() ||
			offer.StartsAt != nil && offer.EndsAt != nil && !offer.StartsAt.Before(*offer.EndsAt) {
			return Catalog{}, fmt.Errorf("invalid shop offer %q", offer.Key)
		}
		if err := inventory.ValidateReward(offer.Reward); err != nil {
			return Catalog{}, fmt.Errorf("invalid shop offer %q: %w", offer.Key, err)
		}
		for _, item := range offer.Reward.Items {
			definition := inventory.Definition(item.Key)
			if definition.Category == assets.Important {
				return Catalog{}, fmt.Errorf("shop offer %q rewards unique important item %q", offer.Key, item.Key)
			}
		}
		seen[offer.Key] = true
	}
	return Catalog{offers: cloneOffers(offers)}, nil
}

func (catalog Catalog) Definitions() []Offer { return cloneOffers(catalog.offers) }

func cloneOffers(offers []Offer) []Offer {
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

func (offer Offer) available(at time.Time) bool {
	return (offer.StartsAt == nil || !at.Before(*offer.StartsAt)) && (offer.EndsAt == nil || at.Before(*offer.EndsAt))
}

func (catalog Catalog) RegisterRoutes(protect httpapi.Player, db *sql.DB) {
	const base = "/v1/player-save/shop"
	protect("GET "+base, func(w http.ResponseWriter, r *http.Request, _ identity.Identity) error {
		at := time.Now().UTC()
		offers := make([]Offer, 0)
		for _, offer := range catalog.offers {
			if offer.available(at) {
				offers = append(offers, offer)
			}
		}
		return httpjson.OK(w, offers, nil)
	})
	protect("POST "+base+"/{offer}/exchange", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		result, err := catalog.Exchange(r.Context(), db, user, r.PathValue("offer"), r.Header.Get("Idempotency-Key"))
		return httpjson.OK(w, result, backpack.HTTPError(err))
	})
}

func (catalog Catalog) Exchange(ctx context.Context, db *sql.DB, user identity.Identity, key, request string) (Exchange, error) {
	if !keys.Valid(key, 64) || !keys.Valid(request, 96) {
		return Exchange{}, postgres.ErrInvalid
	}
	return postgres.InTx(ctx, db, func(tx *sql.Tx) (Exchange, error) {
		writer, err := backpack.LockSessionTx(ctx, tx, user)
		if err != nil {
			return Exchange{}, err
		}
		var priorKey string
		var raw []byte
		err = tx.QueryRowContext(ctx, `SELECT offer_key,response FROM player_shop_exchanges
			WHERE account_id=$1 AND request_id=$2`, user.ID, request).Scan(&priorKey, &raw)
		if err == nil {
			if priorKey != key {
				return Exchange{}, postgres.ErrConflict
			}
			var prior Exchange
			err = json.Unmarshal(raw, &prior)
			return prior, err
		}
		if !postgres.IsMissing(err) {
			return Exchange{}, err
		}
		index := slices.IndexFunc(catalog.offers, func(offer Offer) bool { return offer.Key == key })
		if index < 0 {
			return Exchange{}, postgres.ErrNotFound
		}
		offer := catalog.offers[index]
		var at time.Time
		if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&at); err != nil {
			return Exchange{}, err
		}
		if !offer.available(at) {
			return Exchange{}, ErrClosed
		}
		if _, spent, err := writer.DebitCurrency(ctx, "shop-cost", request, offer.Currency, offer.Price); err != nil || !spent {
			if err == nil {
				err = ErrFunds
			}
			return Exchange{}, err
		}
		delivery, err := writer.Deliver(ctx, assets.GoldCurrency, "shop", request, offer.Reward)
		if err != nil {
			return Exchange{}, err
		}
		result := Exchange{Offer: key, Currency: offer.Currency, Price: offer.Price, ExchangedAt: at.UTC(), Delivery: delivery}
		raw, err = json.Marshal(result)
		if err != nil {
			return Exchange{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO player_shop_exchanges (account_id,request_id,offer_key,response)
			VALUES ($1,$2,$3,$4)`, user.ID, request, key, raw)
		return result, err
	})
}
