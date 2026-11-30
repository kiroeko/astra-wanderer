package commerce

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type OrderState string

const (
	OrderPaid        OrderState = "paid"
	OrderRefunded    OrderState = "refund"
	OrderChargedBack OrderState = "chargeback"
)

type PurchaseEvidence struct {
	Order, Product, Currency string
	Amount                   int64
	// Exactly one owner comes from verified merchant attribution.
	ExternalAccountID string
	AccountID         string
}

type OrderEvidence struct {
	Purchase PurchaseEvidence
	State    OrderState
}

func (order OrderEvidence) Valid() bool {
	p := order.Purchase
	return (order.State == OrderPaid || order.State == OrderRefunded || order.State == OrderChargedBack) &&
		keys.Valid(p.Order, 64) && keys.Valid(p.Product, 64) && ValidCurrency(p.Currency) && p.Amount > 0 &&
		(keys.Valid(p.ExternalAccountID, 96) && p.AccountID == "" || keys.Valid(p.AccountID, 64) && p.ExternalAccountID == "")
}

func ValidCurrency(value string) bool {
	return len(value) == 3 && strings.IndexFunc(value, func(r rune) bool { return r < 'A' || r > 'Z' }) == -1
}

type Receipt struct {
	Provider  string           `json:"provider"`
	Order     string           `json:"order_id"`
	Character string           `json:"character_id"`
	Product   string           `json:"product"`
	Gold      int64            `json:"gold"`
	Item      assets.ItemStack `json:"item"`
}

type Fulfillment struct {
	Receipt
	Account string

	merchantCurrency string
	merchantAmount   int64
	externalOwner    []byte
}

func (p Fulfillment) Matches(proof PurchaseEvidence) bool {
	if proof.Order != p.Order || p.Product != proof.Product || p.merchantCurrency != proof.Currency || p.merchantAmount != proof.Amount {
		return false
	}
	if len(p.externalOwner) == 0 {
		return proof.ExternalAccountID == "" && proof.AccountID == p.Account
	}
	return proof.AccountID == "" && keys.Valid(proof.ExternalAccountID, 96) &&
		bytes.Equal(p.externalOwner, identity.ProviderOwnerHash(proof.ExternalAccountID))
}

type orderReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func ReadFulfillment(ctx context.Context, db orderReader, provider, order string) (Fulfillment, error) {
	stored := Fulfillment{Receipt: Receipt{Provider: provider, Order: order}}
	err := db.QueryRowContext(ctx, `SELECT account_id, character_id, product_key, currency, external_owner_hash,
		amount, gold, item_key, quantity FROM platform_purchases WHERE provider_key = $1 AND order_id = $2`, provider, order).
		Scan(&stored.Account, &stored.Character, &stored.Product, &stored.merchantCurrency, &stored.externalOwner,
			&stored.merchantAmount, &stored.Gold, &stored.Item.Key, &stored.Item.Quantity)
	return stored, err
}

var ErrOrderReversed = errors.New("platform order reversed")

// LockedOrder serializes delivery and refund processing for one provider order
// inside the caller's transaction. Acquire it before locking accounts and assets.
type LockedOrder struct {
	tx       *sql.Tx
	provider string
	order    string
}

func LockOrderTx(ctx context.Context, tx *sql.Tx, provider, order string) (LockedOrder, error) {
	if tx == nil || !keys.Valid(provider, 24) || !keys.Valid(order, 64) {
		return LockedOrder{}, postgres.ErrInvalid
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "platform-order:"+provider+"/"+order); err != nil {
		return LockedOrder{}, err
	}
	return LockedOrder{tx: tx, provider: provider, order: order}, nil
}

type Offer struct {
	Currency string           `json:"currency"`
	Amount   int64            `json:"amount"`
	Gold     int64            `json:"gold"`
	Item     assets.ItemStack `json:"item"`
}

// Fulfill records the order and credits assets using the locked order's
// transaction. The application verifies merchant evidence and authorizes the buyer.
func (w LockedOrder) Fulfill(ctx context.Context, proof PurchaseEvidence, account, character, rewardCurrency string, offer Offer) (Receipt, error) {
	if w.tx == nil || proof.Order != w.order || !assets.ValidCurrency(rewardCurrency) {
		return Receipt{}, postgres.ErrInvalid
	}
	var reversed bool
	if err := w.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM platform_purchase_reversals
		WHERE provider_key = $1 AND order_id = $2 UNION ALL SELECT 1 FROM platform_unfulfilled_reversals
		WHERE provider_key = $1 AND order_id = $2)`, w.provider, w.order).Scan(&reversed); err != nil {
		return Receipt{}, err
	}
	if reversed {
		return Receipt{}, ErrOrderReversed
	}
	previous, err := ReadFulfillment(ctx, w.tx, w.provider, w.order)
	if err == nil {
		if previous.Account != account || previous.Character != character || !previous.Matches(proof) {
			return Receipt{}, postgres.ErrConflict
		}
		return previous.Receipt, nil
	}
	if !postgres.IsMissing(err) {
		return Receipt{}, err
	}
	if offer.Amount <= 0 || offer.Amount != proof.Amount || offer.Currency != proof.Currency {
		return Receipt{}, identity.ErrForbidden
	}
	writer, err := assets.LockOwnedActiveCharacterTx(ctx, w.tx, account, character)
	if err != nil {
		return Receipt{}, err
	}
	out := Receipt{Provider: w.provider, Order: w.order, Character: character, Product: proof.Product, Gold: offer.Gold, Item: offer.Item}
	if _, err := w.tx.ExecContext(ctx, `INSERT INTO platform_purchases
		(provider_key, order_id, account_id, character_id, product_key, gold, item_key, quantity, amount, currency, external_owner_hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`, out.Provider, out.Order, account, out.Character, out.Product,
		out.Gold, out.Item.Key, out.Item.Quantity, proof.Amount, proof.Currency, identity.ProviderOwnerHash(proof.ExternalAccountID)); err != nil {
		return Receipt{}, postgres.DuplicateRecord(err)
	}
	var credits assets.WalletAmounts
	if out.Gold != 0 {
		credits = assets.WalletAmounts{rewardCurrency: out.Gold}
	}
	err = writer.CreditReward(ctx, rewardCurrency, "purchase", out.Provider+"/"+out.Order, credits, out.Item)
	return out, err
}

type PurchaseReversal struct {
	Kind        OrderState `json:"kind"`
	Status      string     `json:"status"`
	ConfirmedAt time.Time  `json:"confirmed_at"`
	RecoveredAt *time.Time `json:"recovered_at,omitempty"`
}

const (
	ReversalRecovered        = "recovered"
	ReversalInsufficient     = "insufficient_assets"
	ReversalOwnerUnavailable = "owner_unavailable"
)

type Reconciliation struct {
	Outcome  string            `json:"outcome"`
	Reversal *PurchaseReversal `json:"reversal,omitempty"`
}

func ReadReversal(ctx context.Context, db orderReader, provider, order string) (*PurchaseReversal, error) {
	var reversal PurchaseReversal
	err := db.QueryRowContext(ctx, `SELECT kind, status, confirmed_at, recovered_at
		FROM platform_purchase_reversals WHERE provider_key = $1 AND order_id = $2`, provider, order).
		Scan(&reversal.Kind, &reversal.Status, &reversal.ConfirmedAt, &reversal.RecoveredAt)
	if postgres.IsMissing(err) {
		return nil, nil
	}
	return &reversal, err
}

// ApplyReport handles verified merchant evidence. A nil report retries a
// confirmed reversal without querying the merchant again.
func (w LockedOrder) ApplyReport(ctx context.Context, report *OrderEvidence,
	recoverAssets func(Fulfillment) (string, error)) (Reconciliation, error) {
	if w.tx == nil || recoverAssets == nil ||
		report != nil && (!report.Valid() || report.Purchase.Order != w.order) {
		return Reconciliation{}, postgres.ErrInvalid
	}
	purchase, err := ReadFulfillment(ctx, w.tx, w.provider, w.order)
	if postgres.IsMissing(err) {
		if report == nil {
			return Reconciliation{}, postgres.ErrNotFound
		}
		return w.recordUnfulfilledReport(ctx, *report)
	}
	if err != nil {
		return Reconciliation{}, err
	}
	var state OrderState
	if report != nil {
		if !purchase.Matches(report.Purchase) {
			return Reconciliation{Outcome: "mismatch"}, nil
		}
		state = report.State
	}
	reversal, err := ReadReversal(ctx, w.tx, w.provider, w.order)
	if err != nil {
		return Reconciliation{}, err
	}
	if reversal == nil {
		if state == "" {
			return Reconciliation{}, postgres.ErrNotFound
		}
		if state == OrderPaid {
			return Reconciliation{Outcome: "paid"}, nil
		}
	} else {
		state = reversal.Kind
		if reversal.Status != ReversalInsufficient {
			return Reconciliation{Outcome: "reversed", Reversal: reversal}, w.confirmRefundRequest(ctx)
		}
	}
	status, err := recoverAssets(purchase)
	if err != nil {
		return Reconciliation{}, err
	}
	var result PurchaseReversal
	err = w.tx.QueryRowContext(ctx, `INSERT INTO platform_purchase_reversals (provider_key, order_id, kind, status, recovered_at)
		VALUES ($1, $2, $3, $4, CASE WHEN $4 = 'recovered' THEN statement_timestamp() ELSE NULL END)
		ON CONFLICT (provider_key, order_id) DO UPDATE SET status = EXCLUDED.status, recovered_at = EXCLUDED.recovered_at
		RETURNING kind, status, confirmed_at, recovered_at`, w.provider, w.order, state, status).
		Scan(&result.Kind, &result.Status, &result.ConfirmedAt, &result.RecoveredAt)
	if err != nil {
		return Reconciliation{}, err
	}
	return Reconciliation{Outcome: "reversed", Reversal: &result}, w.confirmRefundRequest(ctx)
}

func (w LockedOrder) recordUnfulfilledReport(ctx context.Context, evidence OrderEvidence) (Reconciliation, error) {
	// Keep immutable evidence without retaining a raw external account identifier.
	raw, err := json.Marshal(evidence.Purchase)
	if err != nil {
		return Reconciliation{}, err
	}
	digest := sha256.Sum256(raw)
	var existing []byte
	err = w.tx.QueryRowContext(ctx, `SELECT evidence_hash FROM platform_unfulfilled_reversals
		WHERE provider_key = $1 AND order_id = $2`, w.provider, w.order).Scan(&existing)
	if err == nil {
		if !bytes.Equal(existing, digest[:]) {
			return Reconciliation{Outcome: "mismatch"}, nil
		}
		return Reconciliation{Outcome: "unfulfilled_reversed"}, nil
	}
	if !postgres.IsMissing(err) {
		return Reconciliation{}, err
	}
	if evidence.State == OrderPaid {
		return Reconciliation{Outcome: "unfulfilled"}, nil
	}
	_, err = w.tx.ExecContext(ctx, `INSERT INTO platform_unfulfilled_reversals (provider_key, order_id, kind, evidence_hash)
		VALUES ($1, $2, $3, $4)`, w.provider, w.order, evidence.State, digest[:])
	return Reconciliation{Outcome: "unfulfilled_reversed"}, err
}
