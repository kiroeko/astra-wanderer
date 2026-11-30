package commerce

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	orders "github.com/kiroeko/astra-wanderer/server/platform/services/economy/commerce"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

const ReconcilePermission = "purchases.reconcile"

type PurchaseReversal = orders.PurchaseReversal
type Reconciliation = orders.Reconciliation

const (
	ReversalRecovered        = orders.ReversalRecovered
	ReversalInsufficient     = orders.ReversalInsufficient
	ReversalOwnerUnavailable = orders.ReversalOwnerUnavailable
)

// ApplyOrderReport applies trusted settlement evidence in the same transaction
// as any necessary inventory and balance recovery.
func (s *Purchases) ApplyOrderReport(ctx context.Context, provider string, evidence VerifiedOrder) (Reconciliation, error) {
	if !evidence.Valid() {
		return Reconciliation{}, postgres.ErrInvalid
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (Reconciliation, error) {
		order, err := orders.LockOrderTx(ctx, tx, provider, evidence.Purchase.Order)
		if err != nil {
			return Reconciliation{}, err
		}
		return order.ApplyReport(ctx, &evidence, func(purchase orders.Fulfillment) (string, error) {
			// Payment evidence outlives the account. Lock it when it exists.
			if _, err := tx.ExecContext(ctx, `SELECT id FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, purchase.Account); err != nil {
				return "", err
			}
			return s.recoverPlatformPurchase(ctx, tx, purchase)
		})
	})
}

func (s *Purchases) reconcilePlatformPurchase(ctx context.Context, tx *sql.Tx, actor identity.Identity, access [32]byte,
	provider, orderID string, verifier OrderVerifier) (Reconciliation, error) {
	purchase, err := orders.ReadFulfillment(ctx, tx, provider, orderID)
	if postgres.IsMissing(err) {
		return Reconciliation{}, postgres.ErrNotFound
	}
	if err != nil {
		return Reconciliation{}, err
	}
	reversal, err := orders.ReadReversal(ctx, tx, provider, orderID)
	if err != nil {
		return Reconciliation{}, err
	}
	var report *VerifiedOrder
	if reversal == nil {
		if verifier == nil {
			return Reconciliation{}, ErrUnavailable
		}
		queryCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		evidence, err := verifier.VerifyOrder(queryCtx, orderID)
		cancel()
		if err != nil {
			return Reconciliation{}, err
		}
		if !evidence.Valid() || !purchase.Matches(evidence.Purchase) {
			return Reconciliation{}, postgres.ErrConflict
		}
		report = &evidence
	}
	order, err := orders.LockOrderTx(ctx, tx, provider, orderID)
	if err != nil {
		return Reconciliation{}, err
	}
	first, second := min(actor.ID, purchase.Account), max(actor.ID, purchase.Account)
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
	return order.ApplyReport(ctx, report, func(purchase orders.Fulfillment) (string, error) {
		return s.recoverPlatformPurchase(ctx, tx, purchase)
	})
}

func (s *Purchases) recoverPlatformPurchase(ctx context.Context, tx *sql.Tx, purchase orders.Fulfillment) (string, error) {
	var character string
	err := tx.QueryRowContext(ctx, `SELECT c.id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = $1 AND c.account_id = $2 AND a.deletion_requested_at IS NULL`,
		purchase.Character, purchase.Account).Scan(&character)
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
	if purchase.Gold != 0 {
		costs = assets.WalletAmounts{s.currency: purchase.Gold}
	}
	recovered, err := writer.ReverseReward(ctx, s.currency, "purchase_refund", purchase.Provider+"/"+purchase.Order, costs, purchase.Item)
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
