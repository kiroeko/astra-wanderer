// Package trading applies trade offers and asset exchanges atomically.
package trading

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type Effects struct {
	AuthorizeOffer func(context.Context, *sql.Tx, string, string) error
	NotifyOffer    func(context.Context, *sql.Tx, string, string, string, any) error
}

type Market struct {
	db       *sql.DB
	currency string
	effects  Effects
}

func New(db *sql.DB, currency string, effects Effects) (*Market, error) {
	if db == nil || !assets.ValidCurrency(currency) {
		return nil, errors.New("trading requires a database and a valid currency")
	}
	return &Market{db: db, currency: currency, effects: effects}, nil
}

type TradeOffer struct {
	ID        string           `json:"id"`
	Seller    string           `json:"seller_id"`
	Buyer     string           `json:"buyer_id"`
	Item      assets.ItemStack `json:"item"`
	Price     int64            `json:"price"`
	Status    string           `json:"status"`
	ExpiresAt time.Time        `json:"expires_at"`
}

const tradeColumns = `id, seller_id, buyer_id, item_key, quantity, price, status, expires_at`

func scanTrade(row interface{ Scan(...any) error }) (TradeOffer, error) {
	var offer TradeOffer
	err := row.Scan(&offer.ID, &offer.Seller, &offer.Buyer, &offer.Item.Key, &offer.Item.Quantity,
		&offer.Price, &offer.Status, &offer.ExpiresAt)
	if postgres.IsMissing(err) {
		return TradeOffer{}, postgres.ErrNotFound
	}
	if offer.Status == "open" && !time.Now().Before(offer.ExpiresAt) {
		offer.Status = "expired"
	}
	return offer, err
}

func (s *Market) OfferTrade(ctx context.Context, account, seller, buyer, request string, item assets.ItemStack, price int64) (TradeOffer, error) {
	if seller == buyer || !keys.Valid(buyer, 64) || !keys.Valid(request, 96) || !keys.Valid(item.Key, 64) ||
		item.Quantity <= 0 || item.Quantity > 1_000_000 || price < 0 || price > 1_000_000_000 {
		return TradeOffer{}, postgres.ErrInvalid
	}
	if err := economy.RequireCharacterOwner(ctx, s.db, account, seller); err != nil {
		return TradeOffer{}, err
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (TradeOffer, error) {
		ids := []string{seller, buyer}
		_, owners, err := economy.LockCharacterOwners(ctx, tx, ids)
		if err != nil {
			return TradeOffer{}, err
		}
		buyerAccount := owners[buyer]
		if s.effects.AuthorizeOffer != nil {
			if err := s.effects.AuthorizeOffer(ctx, tx, account, buyerAccount); err != nil {
				return TradeOffer{}, err
			}
		}
		prior, err := scanTrade(tx.QueryRowContext(ctx, `SELECT `+tradeColumns+` FROM trade_offers WHERE seller_id = $1 AND request_id = $2`, seller, request))
		if err == nil {
			if prior.Buyer != buyer || prior.Price != price || prior.Item != item {
				return TradeOffer{}, postgres.ErrConflict
			}
			return prior, nil
		}
		if !errors.Is(err, postgres.ErrNotFound) {
			return TradeOffer{}, err
		}
		if err := identity.RequireActiveTx(ctx, tx, []string{account, buyerAccount}); err != nil {
			return TradeOffer{}, err
		}
		owner, _, err := assets.InventoryOwner(ctx, tx, seller)
		if err != nil {
			return TradeOffer{}, err
		}
		quantity, err := assets.ReadItemQuantity(ctx, tx, owner, item.Key)
		if err != nil {
			return TradeOffer{}, err
		}
		if quantity < item.Quantity {
			return TradeOffer{}, postgres.ErrConflict
		}
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM trade_offers WHERE seller_id = $1 AND status = 'open'
			AND expires_at > statement_timestamp()`, seller).Scan(&active); err != nil {
			return TradeOffer{}, err
		}
		if active >= 20 {
			return TradeOffer{}, postgres.ErrConflict
		}
		offer := TradeOffer{ID: rand.Text(), Seller: seller, Buyer: buyer, Item: item, Price: price, Status: "open",
			ExpiresAt: time.Now().UTC().Add(15 * time.Minute).Truncate(time.Microsecond)}
		_, err = tx.ExecContext(ctx, `INSERT INTO trade_offers
			(id, seller_id, buyer_id, item_key, quantity, price, request_id, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			offer.ID, seller, buyer, item.Key, item.Quantity, price, request, offer.ExpiresAt)
		if err != nil {
			return TradeOffer{}, postgres.DuplicateRecord(err)
		}
		if s.effects.NotifyOffer != nil {
			return offer, s.effects.NotifyOffer(ctx, tx, buyerAccount, "trade-offer/"+offer.ID, "trade_offer",
				map[string]string{"trade_id": offer.ID, "character_id": buyer})
		}
		return offer, nil
	})
}

func (s *Market) Trades(ctx context.Context, account, character string) ([]TradeOffer, error) {
	if err := economy.RequireCharacterOwner(ctx, s.db, account, character); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+tradeColumns+` FROM trade_offers WHERE seller_id = $1 OR buyer_id = $2
		ORDER BY created_at DESC, id DESC LIMIT 100`, character, character)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]TradeOffer, 0)
	for rows.Next() {
		offer, err := scanTrade(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, offer)
	}
	return list, rows.Err()
}

func (s *Market) AcceptTrade(ctx context.Context, account, offerID string) (TradeOffer, error) {
	return s.finishTrade(ctx, account, offerID, true)
}

func (s *Market) CancelTrade(ctx context.Context, account, offerID string) (TradeOffer, error) {
	return s.finishTrade(ctx, account, offerID, false)
}

func (s *Market) finishTrade(ctx context.Context, account, offerID string, accept bool) (TradeOffer, error) {
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (TradeOffer, error) {
		// Read the immutable participants, then lock accounts and characters
		// ahead of the offer row, matching the account retirement order.
		offer, err := scanTrade(tx.QueryRowContext(ctx, `SELECT `+tradeColumns+` FROM trade_offers WHERE id = $1`, offerID))
		if err != nil {
			return TradeOffer{}, err
		}
		actor, next := offer.Seller, "cancelled"
		if accept {
			actor, next = offer.Buyer, "accepted"
		}
		ids := []string{offer.Seller, offer.Buyer}
		owners, err := economy.CharacterOwners(ctx, tx, ids)
		if err != nil {
			return TradeOffer{}, err
		}
		if owners[actor] != account {
			return TradeOffer{}, identity.ErrForbidden
		}
		if accept {
			if err := economy.LockAccounts(ctx, tx, owners, nil, nil); err != nil {
				return TradeOffer{}, err
			}
		}
		writers, err := assets.LockCharactersTx(ctx, tx, ids)
		if err != nil {
			return TradeOffer{}, err
		}
		offer, err = scanTrade(tx.QueryRowContext(ctx, `SELECT `+tradeColumns+` FROM trade_offers WHERE id = $1 FOR UPDATE`, offerID))
		if err != nil {
			return TradeOffer{}, err
		}
		if offer.Status == next {
			return offer, nil
		}
		if offer.Status != "open" {
			return TradeOffer{}, postgres.ErrConflict
		}
		if accept {
			if err := identity.RequireActiveTx(ctx, tx, []string{owners[offer.Seller], owners[offer.Buyer]}); err != nil {
				return TradeOffer{}, err
			}
			if err := s.exchange(ctx, writers, offer); err != nil {
				return TradeOffer{}, err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE trade_offers SET status = $1 WHERE id = $2`, next, offerID)
		offer.Status = next
		return offer, err
	})
}

func (s *Market) exchange(ctx context.Context, writers assets.LockedCharacters, offer TradeOffer) error {
	exchanged, err := writers.For(offer.Seller).ExchangeWith(ctx, writers.For(offer.Buyer), s.currency, offer.ID, offer.Item, offer.Price)
	if err != nil {
		return economy.AssetError(err)
	}
	if !exchanged {
		return postgres.ErrConflict
	}
	return nil
}
