package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"slices"
	"time"
)

type TradeOffer struct {
	ID        string    `json:"id"`
	Seller    string    `json:"seller_id"`
	Buyer     string    `json:"buyer_id"`
	Item      ItemStack `json:"item"`
	Price     int64     `json:"price"`
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expires_at"`
}

const tradeColumns = `id, seller_id, buyer_id, item_key, quantity, price, status, expires_at`

func scanTrade(row rowScanner) (TradeOffer, error) {
	var offer TradeOffer
	err := row.Scan(&offer.ID, &offer.Seller, &offer.Buyer, &offer.Item.Key, &offer.Item.Quantity,
		&offer.Price, &offer.Status, &offer.ExpiresAt)
	if isMissing(err) {
		return TradeOffer{}, ErrNotFound
	}
	if offer.Status == "open" && !time.Now().Before(offer.ExpiresAt) {
		offer.Status = "expired"
	}
	return offer, err
}

func (s *Store) OfferTrade(ctx context.Context, account, seller, buyer, request string, item ItemStack, price int64) (TradeOffer, error) {
	if seller == buyer || !validKey(buyer, 64) || !validKey(request, 96) || !validKey(item.Key, 64) ||
		item.Quantity <= 0 || item.Quantity > 1_000_000 || price < 0 || price > 1_000_000_000 {
		return TradeOffer{}, ErrInvalid
	}
	if err := s.ownsCharacter(ctx, account, seller); err != nil {
		return TradeOffer{}, err
	}
	return withTx(ctx, s, func(tx *sql.Tx) (TradeOffer, error) {
		ids := []string{seller, buyer}
		slices.Sort(ids)
		if err := lockCharacters(ctx, tx, ids); err != nil {
			return TradeOffer{}, err
		}
		var buyerAccount string
		if err := tx.QueryRowContext(ctx, `SELECT account_id FROM characters WHERE id = ?`, buyer).Scan(&buyerAccount); err != nil {
			return TradeOffer{}, err
		}
		if err := ensureUnblocked(ctx, tx, orderedPair(account, buyerAccount)); err != nil {
			return TradeOffer{}, err
		}
		prior, err := scanTrade(tx.QueryRowContext(ctx, `SELECT `+tradeColumns+` FROM trade_offers WHERE seller_id = ? AND request_id = ?`, seller, request))
		if err == nil {
			if prior.Buyer != buyer || prior.Price != price || prior.Item != item {
				return TradeOffer{}, ErrConflict
			}
			return prior, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return TradeOffer{}, err
		}
		var quantity int64
		err = tx.QueryRowContext(ctx, `SELECT quantity FROM item_stacks WHERE character_id = ? AND item_key = ?`, seller, item.Key).Scan(&quantity)
		if err != nil && !isMissing(err) {
			return TradeOffer{}, err
		}
		if quantity < item.Quantity {
			return TradeOffer{}, ErrConflict
		}
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM trade_offers WHERE seller_id = ? AND status = 'open'
			AND expires_at > UTC_TIMESTAMP(6)`, seller).Scan(&active); err != nil {
			return TradeOffer{}, err
		}
		if active >= 20 {
			return TradeOffer{}, ErrConflict
		}
		offer := TradeOffer{ID: rand.Text(), Seller: seller, Buyer: buyer, Item: item, Price: price, Status: "open",
			ExpiresAt: time.Now().UTC().Add(15 * time.Minute).Truncate(time.Microsecond)}
		_, err = tx.ExecContext(ctx, `INSERT INTO trade_offers
			(id, seller_id, buyer_id, item_key, quantity, price, request_id, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			offer.ID, seller, buyer, item.Key, item.Quantity, price, request, offer.ExpiresAt)
		if err != nil {
			return TradeOffer{}, duplicateRecord(err)
		}
		return offer, notify(ctx, tx, buyerAccount, "trade-offer/"+offer.ID, "trade_offer",
			map[string]string{"trade_id": offer.ID, "character_id": buyer})
	})
}

func (s *Store) Trades(ctx context.Context, account, character string) ([]TradeOffer, error) {
	if err := s.ownsCharacter(ctx, account, character); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+tradeColumns+` FROM trade_offers WHERE seller_id = ? OR buyer_id = ?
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

func (s *Store) AcceptTrade(ctx context.Context, account, offerID string) (TradeOffer, error) {
	return s.finishTrade(ctx, account, offerID, true)
}

func (s *Store) CancelTrade(ctx context.Context, account, offerID string) (TradeOffer, error) {
	return s.finishTrade(ctx, account, offerID, false)
}

func (s *Store) finishTrade(ctx context.Context, account, offerID string, accept bool) (TradeOffer, error) {
	return withTx(ctx, s, func(tx *sql.Tx) (TradeOffer, error) {
		// Use the immutable participants to acquire character locks before the offer row.
		offer, err := scanTrade(tx.QueryRowContext(ctx, `SELECT `+tradeColumns+` FROM trade_offers WHERE id = ?`, offerID))
		if err != nil {
			return TradeOffer{}, err
		}
		actor, next := offer.Seller, "cancelled"
		if accept {
			actor, next = offer.Buyer, "accepted"
		}
		var owner string
		if err := tx.QueryRowContext(ctx, `SELECT account_id FROM characters WHERE id = ?`, actor).Scan(&owner); err != nil {
			return TradeOffer{}, err
		}
		if owner != account {
			return TradeOffer{}, ErrForbidden
		}
		ids := []string{offer.Seller, offer.Buyer}
		slices.Sort(ids)
		if err := lockCharacters(ctx, tx, ids); err != nil {
			return TradeOffer{}, err
		}
		offer, err = scanTrade(tx.QueryRowContext(ctx, `SELECT `+tradeColumns+` FROM trade_offers WHERE id = ? FOR UPDATE`, offerID))
		if err != nil {
			return TradeOffer{}, err
		}
		if offer.Status == next {
			return offer, nil
		}
		if offer.Status != "open" {
			return TradeOffer{}, ErrConflict
		}
		if accept {
			if err := exchange(ctx, tx, offer); err != nil {
				return TradeOffer{}, err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE trade_offers SET status = ? WHERE id = ?`, next, offerID)
		offer.Status = next
		return offer, err
	})
}

func exchange(ctx context.Context, tx *sql.Tx, offer TradeOffer) error {
	result, err := tx.ExecContext(ctx, `UPDATE item_stacks SET quantity = quantity - ?
		WHERE character_id = ? AND item_key = ? AND quantity >= ?`,
		offer.Item.Quantity, offer.Seller, offer.Item.Key, offer.Item.Quantity)
	if err := mustChange(result, err); err != nil {
		return err
	}
	if offer.Price > 0 {
		result, err := tx.ExecContext(ctx, `UPDATE wallets SET gold = gold - ? WHERE character_id = ? AND gold >= ?`,
			offer.Price, offer.Buyer, offer.Price)
		if err := mustChange(result, err); err != nil {
			return err
		}
		if err := addGold(ctx, tx, offer.Seller, offer.Price); err != nil {
			return err
		}
	}
	if err := addItem(ctx, tx, offer.Buyer, offer.Item); err != nil {
		return err
	}
	sold := ItemStack{Key: offer.Item.Key, Quantity: -offer.Item.Quantity}
	if err := recordAssets(ctx, tx, offer.Seller, "trade", offer.ID, offer.Price, sold); err != nil {
		return err
	}
	return recordAssets(ctx, tx, offer.Buyer, "trade", offer.ID, -offer.Price, offer.Item)
}

func mustChange(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return ErrConflict
	}
	return err
}
