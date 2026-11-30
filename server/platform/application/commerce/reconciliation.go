package commerce

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const ReconcilePermission = "purchases.reconcile"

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

type fulfilledPlatformPurchase struct {
	account, character, product, currency string
	ownerHash                             []byte
	amount, gold                          int64
	item                                  assets.ItemStack
}

func readPlatformPurchaseReversal(ctx context.Context, db economy.Reader, provider, order string) (*PurchaseReversal, error) {
	var reversal PurchaseReversal
	err := db.QueryRowContext(ctx, `SELECT kind, status, confirmed_at, recovered_at
		FROM platform_purchase_reversals WHERE provider_key = $1 AND order_id = $2`, provider, order).
		Scan(&reversal.Kind, &reversal.Status, &reversal.ConfirmedAt, &reversal.RecoveredAt)
	if postgres.IsMissing(err) {
		return nil, nil
	}
	return &reversal, err
}

func (p fulfilledPlatformPurchase) matches(order string, proof VerifiedPurchase) bool {
	if proof.Order != order || p.product != proof.Product || p.currency != proof.Currency || p.amount != proof.Amount {
		return false
	}
	if len(p.ownerHash) == 0 {
		return proof.ExternalAccountID == "" && proof.AccountID == p.account
	}
	return proof.AccountID == "" && keys.Valid(proof.ExternalAccountID, 96) &&
		bytes.Equal(p.ownerHash, identity.ProviderOwnerHash(proof.ExternalAccountID))
}

func readFulfilledPlatformPurchase(ctx context.Context, tx economy.Reader, provider, order string) (fulfilledPlatformPurchase, error) {
	var purchase fulfilledPlatformPurchase
	err := tx.QueryRowContext(ctx, `SELECT account_id, character_id, product_key, currency, external_owner_hash,
		amount, gold, item_key, quantity FROM platform_purchases WHERE provider_key = $1 AND order_id = $2`, provider, order).
		Scan(&purchase.account, &purchase.character, &purchase.product, &purchase.currency, &purchase.ownerHash,
			&purchase.amount, &purchase.gold, &purchase.item.Key, &purchase.item.Quantity)
	return purchase, err
}

func (order VerifiedOrder) validSettlement() bool {
	p := order.Purchase
	return (order.State == OrderPaid || order.State == OrderRefunded || order.State == OrderChargedBack) &&
		keys.Valid(p.Order, 64) && keys.Valid(p.Product, 64) && ValidCurrency(p.Currency) && p.Amount > 0 &&
		(keys.Valid(p.ExternalAccountID, 96) && p.AccountID == "" || keys.Valid(p.AccountID, 64) && p.ExternalAccountID == "")
}

// ApplyPlatformOrderReport applies evidence from a trusted settlement adapter.
// A reversal reported before delivery remains a fence against a stale paid proof.
func (s *Purchases) ApplyOrderReport(ctx context.Context, provider string, evidence VerifiedOrder) (Reconciliation, error) {
	if !keys.Valid(provider, 24) || !evidence.validSettlement() {
		return Reconciliation{}, postgres.ErrInvalid
	}
	order := evidence.Purchase.Order
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (Reconciliation, error) {
		if err := LockOrderTx(ctx, tx, provider, order); err != nil {
			return Reconciliation{}, err
		}
		purchase, err := readFulfilledPlatformPurchase(ctx, tx, provider, order)
		if postgres.IsMissing(err) {
			return recordUnfulfilledPlatformOrder(ctx, tx, provider, evidence)
		}
		if err != nil {
			return Reconciliation{}, err
		}
		if !purchase.matches(order, evidence.Purchase) {
			return Reconciliation{Outcome: "mismatch"}, nil
		}
		if _, err := tx.ExecContext(ctx, `SELECT id FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, purchase.account); err != nil {
			return Reconciliation{}, err
		}
		return s.finishPlatformOrderReconciliation(ctx, tx, provider, order, purchase, evidence.State)
	})
}

func recordUnfulfilledPlatformOrder(ctx context.Context, tx *sql.Tx, provider string, evidence VerifiedOrder) (Reconciliation, error) {
	const selectHash = `SELECT evidence_hash FROM platform_unfulfilled_reversals WHERE provider_key = $1 AND order_id = $2`
	purchase := evidence.Purchase
	// Persist a digest of the immutable order attributes, without retaining a raw account identifier.
	raw, err := json.Marshal(purchase)
	if err != nil {
		return Reconciliation{}, err
	}
	digest := sha256.Sum256(raw)
	var existing []byte
	err = tx.QueryRowContext(ctx, selectHash, provider, purchase.Order).Scan(&existing)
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
	_, err = tx.ExecContext(ctx, `INSERT INTO platform_unfulfilled_reversals (provider_key, order_id, kind, evidence_hash)
		VALUES ($1, $2, $3, $4)`, provider, purchase.Order, evidence.State, digest[:])
	return Reconciliation{Outcome: "unfulfilled_reversed"}, err
}

func (s *Purchases) reconcilePlatformPurchase(ctx context.Context, tx *sql.Tx, actor identity.Identity, access [32]byte,
	provider, order string, verifier OrderVerifier) (Reconciliation, error) {
	purchase, err := readFulfilledPlatformPurchase(ctx, tx, provider, order)
	if postgres.IsMissing(err) {
		return Reconciliation{}, postgres.ErrNotFound
	}
	if err != nil {
		return Reconciliation{}, err
	}
	reversal, err := readPlatformPurchaseReversal(ctx, tx, provider, order)
	if err != nil {
		return Reconciliation{}, err
	}
	var state OrderState
	if reversal == nil {
		if verifier == nil {
			return Reconciliation{}, ErrUnavailable
		}
		queryCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		evidence, err := verifier.VerifyOrder(queryCtx, order)
		cancel()
		if err != nil {
			return Reconciliation{}, err
		}
		state = evidence.State
		if !evidence.validSettlement() || !purchase.matches(order, evidence.Purchase) {
			return Reconciliation{}, postgres.ErrConflict
		}
	}
	if err := LockOrderTx(ctx, tx, provider, order); err != nil {
		return Reconciliation{}, err
	}
	// Lock accounts in ID order. The receipt and its evidence outlive the buyer.
	first, second := min(actor.ID, purchase.account), max(actor.ID, purchase.account)
	if _, err := tx.ExecContext(ctx, `SELECT id FROM accounts WHERE id IN ($1, $2) ORDER BY id FOR NO KEY UPDATE`,
		first, second); err != nil {
		return Reconciliation{}, err
	}
	if err := staff.RequireTx(ctx, tx, actor, "purchases.read", ReconcilePermission); err != nil {
		return Reconciliation{}, err
	}
	if err := identity.LockAccessSession(ctx, tx, actor, access); err != nil {
		return Reconciliation{}, err
	}
	return s.finishPlatformOrderReconciliation(ctx, tx, provider, order, purchase, state)
}

// The caller holds the order gate and locks any extant owner account before
// changing the reversal and asset balances in the same transaction.
func (s *Purchases) finishPlatformOrderReconciliation(ctx context.Context, tx *sql.Tx, provider, order string,
	purchase fulfilledPlatformPurchase, state OrderState) (Reconciliation, error) {
	reversal, err := readPlatformPurchaseReversal(ctx, tx, provider, order)
	if err != nil {
		return Reconciliation{}, err
	}
	if reversal == nil && state == OrderPaid {
		return Reconciliation{Outcome: "paid"}, nil
	}
	if reversal != nil {
		state = reversal.Kind
		if reversal.Status != ReversalInsufficient {
			return Reconciliation{Outcome: "reversed", Reversal: reversal}, confirmPlatformRefundRequest(ctx, tx, provider, order)
		}
	}
	status, err := s.recoverPlatformPurchase(ctx, tx, provider+"/"+order, purchase)
	if err != nil {
		return Reconciliation{}, err
	}
	var result PurchaseReversal
	err = tx.QueryRowContext(ctx, `INSERT INTO platform_purchase_reversals (provider_key, order_id, kind, status, recovered_at)
		VALUES ($1, $2, $3, $4, CASE WHEN $4 = 'recovered' THEN statement_timestamp() ELSE NULL END)
		ON CONFLICT (provider_key, order_id) DO UPDATE SET status = EXCLUDED.status, recovered_at = EXCLUDED.recovered_at
		RETURNING kind, status, confirmed_at, recovered_at`, provider, order, state, status).
		Scan(&result.Kind, &result.Status, &result.ConfirmedAt, &result.RecoveredAt)
	if err != nil {
		return Reconciliation{}, err
	}
	return Reconciliation{Outcome: "reversed", Reversal: &result}, confirmPlatformRefundRequest(ctx, tx, provider, order)
}

func (s *Purchases) recoverPlatformPurchase(ctx context.Context, tx *sql.Tx, receipt string, purchase fulfilledPlatformPurchase) (string, error) {
	var character string
	err := tx.QueryRowContext(ctx, `SELECT c.id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = $1 AND c.account_id = $2 AND a.deletion_requested_at IS NULL`,
		purchase.character, purchase.account).Scan(&character)
	if postgres.IsMissing(err) {
		return ReversalOwnerUnavailable, nil
	}
	if err != nil {
		return "", err
	}
	writer, err := assets.LockCharacterTx(ctx, tx, character)
	if err != nil {
		return "", err
	}
	var costs assets.WalletAmounts
	if purchase.gold != 0 {
		costs = assets.WalletAmounts{s.currency: purchase.gold}
	}
	recovered, err := writer.ReverseReward(ctx, s.currency, "purchase_refund", receipt, costs, purchase.item)
	if err != nil {
		return "", err
	}
	if !recovered {
		return ReversalInsufficient, nil
	}
	return ReversalRecovered, nil
}

func (s *Purchases) Reconcile(ctx context.Context, actor identity.Identity, access [32]byte,
	provider, order, request, reason string, verifier OrderVerifier) (Reconciliation, error) {
	return staff.RecordChange(ctx, s.db, actor, ReconcilePermission, request, "reconcile_platform_purchase",
		provider+"/"+order, reason, nil, func(tx *sql.Tx) (Reconciliation, error) {
			return s.reconcilePlatformPurchase(ctx, tx, actor, access, provider, order, verifier)
		})
}
