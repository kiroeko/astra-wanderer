package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const reconcilePlatformPurchasePermission = "purchases.reconcile"

var errPlatformOrderReversed = &HTTPError{Status: http.StatusConflict, Code: "platform_order_reversed"}

type platformPurchaseReversal struct {
	Kind        PlatformOrderState `json:"kind"`
	Status      string             `json:"status"`
	ConfirmedAt time.Time          `json:"confirmed_at"`
	RecoveredAt *time.Time         `json:"recovered_at,omitempty"`
}

const (
	reversalRecovered        = "recovered"
	reversalInsufficient     = "insufficient_assets"
	reversalOwnerUnavailable = "owner_unavailable"
)

type platformReconciliation struct {
	Outcome  string                    `json:"outcome"`
	Reversal *platformPurchaseReversal `json:"reversal,omitempty"`
}

type fulfilledPlatformPurchase struct {
	account, character, product, currency string
	ownerHash                             []byte
	amount, gold                          int64
	item                                  ItemStack
}

func platformOwnerHash(id string) []byte {
	if id == "" {
		return []byte{}
	}
	sum := sha256.Sum256([]byte(id))
	return sum[:]
}

func readPlatformPurchaseReversal(ctx context.Context, db rowQuery, provider, order string) (*platformPurchaseReversal, error) {
	var reversal platformPurchaseReversal
	err := db.QueryRowContext(ctx, `SELECT kind, status, confirmed_at, recovered_at
		FROM platform_purchase_reversals WHERE provider_key = $1 AND order_id = $2`, provider, order).
		Scan(&reversal.Kind, &reversal.Status, &reversal.ConfirmedAt, &reversal.RecoveredAt)
	if IsMissing(err) {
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
	return proof.AccountID == "" && ValidKey(proof.ExternalAccountID, 96) &&
		bytes.Equal(p.ownerHash, platformOwnerHash(proof.ExternalAccountID))
}

func (a *API) reconcileOperatorPlatformPurchase(w http.ResponseWriter, r *http.Request, actor Identity) error {
	provider, order := r.PathValue("provider"), r.PathValue("order")
	if !ValidKey(provider, 24) || !ValidKey(order, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if err := a.authorizeOperator(r.Context(), actor, "purchases.read"); err != nil {
		return err
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	receipt, err := recordOperatorChange(ctx, a.store, actor, reconcilePlatformPurchasePermission,
		r.Header.Get("Idempotency-Key"), "reconcile_platform_purchase", provider+"/"+order, input.Reason, nil,
		func(tx *sql.Tx) (platformReconciliation, error) {
			return reconcilePlatformPurchase(ctx, tx, actor, access, provider, order, a.platforms[provider].OrderVerifier)
		})
	return Respond(w, receipt, err)
}

func reconcilePlatformPurchase(ctx context.Context, tx *sql.Tx, actor Identity, access [32]byte,
	provider, order string, verifier PlatformOrderVerifier) (platformReconciliation, error) {
	var purchase fulfilledPlatformPurchase
	err := tx.QueryRowContext(ctx, `SELECT account_id, character_id, product_key, currency, external_owner_hash,
		amount, gold, item_key, quantity FROM platform_purchases WHERE provider_key = $1 AND order_id = $2`, provider, order).
		Scan(&purchase.account, &purchase.character, &purchase.product, &purchase.currency, &purchase.ownerHash,
			&purchase.amount, &purchase.gold, &purchase.item.Key, &purchase.item.Quantity)
	if IsMissing(err) {
		return platformReconciliation{}, ErrNotFound
	}
	if err != nil {
		return platformReconciliation{}, err
	}
	reversal, err := readPlatformPurchaseReversal(ctx, tx, provider, order)
	if err != nil {
		return platformReconciliation{}, err
	}
	var state PlatformOrderState
	if reversal == nil {
		if verifier == nil {
			return platformReconciliation{}, errPlatformUnavailable
		}
		queryCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		evidence, err := verifier.VerifyOrder(queryCtx, order)
		cancel()
		if err != nil {
			return platformReconciliation{}, err
		}
		state = evidence.State
		if !purchase.matches(order, evidence.Purchase) ||
			state != PlatformOrderPaid && state != PlatformOrderRefunded && state != PlatformOrderChargedBack {
			return platformReconciliation{}, ErrConflict
		}
	}
	// Lock accounts before the order and assets. An order and its evidence outlive the player account.
	pair := orderedPair(actor.ID, purchase.account)
	if _, err := tx.ExecContext(ctx, `SELECT id FROM accounts WHERE id IN ($1, $2) ORDER BY id FOR NO KEY UPDATE`,
		pair.first, pair.second); err != nil {
		return platformReconciliation{}, err
	}
	if err := requireOperatorPermissions(ctx, tx, actor, "purchases.read", reconcilePlatformPurchasePermission); err != nil {
		return platformReconciliation{}, err
	}
	if err := lockAccessSession(ctx, tx, actor, access); err != nil {
		return platformReconciliation{}, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT order_id FROM platform_purchases WHERE provider_key = $1 AND order_id = $2 FOR UPDATE`,
		provider, order); err != nil {
		return platformReconciliation{}, err
	}
	reversal, err = readPlatformPurchaseReversal(ctx, tx, provider, order)
	if err != nil {
		return platformReconciliation{}, err
	}
	if reversal == nil && state == PlatformOrderPaid {
		return platformReconciliation{Outcome: "paid"}, nil
	}
	if reversal != nil {
		state = reversal.Kind
		if reversal.Status != reversalInsufficient {
			return platformReconciliation{Outcome: "reversed", Reversal: reversal}, nil
		}
	}
	status, err := recoverPlatformPurchase(ctx, tx, provider+"/"+order, purchase)
	if err != nil {
		return platformReconciliation{}, err
	}
	var result platformPurchaseReversal
	err = tx.QueryRowContext(ctx, `INSERT INTO platform_purchase_reversals (provider_key, order_id, kind, status, recovered_at)
		VALUES ($1, $2, $3, $4, CASE WHEN $4 = 'recovered' THEN statement_timestamp() ELSE NULL END)
		ON CONFLICT (provider_key, order_id) DO UPDATE SET status = EXCLUDED.status, recovered_at = EXCLUDED.recovered_at
		RETURNING kind, status, confirmed_at, recovered_at`, provider, order, state, status).
		Scan(&result.Kind, &result.Status, &result.ConfirmedAt, &result.RecoveredAt)
	return platformReconciliation{Outcome: "reversed", Reversal: &result}, err
}

func recoverPlatformPurchase(ctx context.Context, tx *sql.Tx, receipt string, purchase fulfilledPlatformPurchase) (string, error) {
	var character string
	err := tx.QueryRowContext(ctx, `SELECT c.id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = $1 AND c.account_id = $2 AND a.deletion_requested_at IS NULL FOR UPDATE OF c`,
		purchase.character, purchase.account).Scan(&character)
	if IsMissing(err) {
		return reversalOwnerUnavailable, nil
	}
	if err != nil {
		return "", err
	}
	recovered, err := assets.ReverseDelivery(ctx, tx, character, GoldCurrency, "purchase_refund", receipt, purchase.gold, purchase.item)
	if err != nil {
		return "", err
	}
	if !recovered {
		return reversalInsufficient, nil
	}
	return reversalRecovered, nil
}
