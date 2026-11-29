package commerce

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type OperatorPurchase struct {
	Provider     string            `json:"provider"`
	Order        string            `json:"order_id"`
	Account      string            `json:"account_id"`
	Character    string            `json:"character_id"`
	Product      string            `json:"product"`
	Amount       string            `json:"amount"`
	Currency     string            `json:"currency"`
	Gold         int64             `json:"gold"`
	Item         assets.ItemStack  `json:"item"`
	RecordedAt   time.Time         `json:"recorded_at"`
	LedgerID     string            `json:"ledger_id,omitempty"`
	CanReconcile bool              `json:"reconciliation_available,omitempty"`
	Reversal     *PurchaseReversal `json:"reversal,omitempty"`
	CanRefund    bool              `json:"refund_available,omitempty"`
	Refund       *RefundRequest    `json:"refund_request,omitempty"`
}

type OperatorPurchasePage struct {
	Purchases []OperatorPurchase `json:"purchases"`
	Next      string             `json:"next,omitempty"`
}

type PurchaseFilter struct {
	Provider, Account, Order string
	From, Until              *time.Time
}

type purchasePosition struct {
	at              time.Time
	provider, order string
}

func (f PurchaseFilter) cursorScope() [sha256.Size]byte {
	dateKey := func(bound *time.Time) string {
		if bound == nil {
			return ""
		}
		return bound.Format(time.RFC3339Nano)
	}
	return sha256.Sum256([]byte(strings.Join([]string{
		"platform-purchases", f.Provider, f.Account, f.Order, dateKey(f.From), dateKey(f.Until),
	}, "|")))
}

func (f PurchaseFilter) cursor(entry OperatorPurchase) string {
	scope := f.cursorScope()
	value := strings.Join([]string{entry.RecordedAt.UTC().Format(time.RFC3339Nano), entry.Provider, entry.Order}, "|")
	return base64.RawURLEncoding.EncodeToString(append(scope[:], value...))
}

func (f PurchaseFilter) parseCursor(cursor string) (purchasePosition, error) {
	var position purchasePosition
	const maxCursorBytes = sha256.Size + len("2006-01-02T15:04:05.999999999Z") + 24 + 64 + 2
	codec := base64.RawURLEncoding.Strict()
	if cursor == "" {
		return position, nil
	}
	if len(cursor) > codec.EncodedLen(maxCursorBytes) {
		return position, postgres.ErrInvalid
	}
	data, err := codec.DecodeString(cursor)
	scope := f.cursorScope()
	if err != nil || len(data) <= sha256.Size || codec.EncodeToString(data) != cursor || !bytes.Equal(data[:sha256.Size], scope[:]) {
		return position, postgres.ErrInvalid
	}
	parts := strings.Split(string(data[sha256.Size:]), "|")
	if len(parts) != 3 || !keys.Valid(parts[1], 24) || !keys.Valid(parts[2], 64) {
		return position, postgres.ErrInvalid
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil || parts[0] != at.UTC().Format(time.RFC3339Nano) {
		return position, postgres.ErrInvalid
	}
	return purchasePosition{at: at, provider: parts[1], order: parts[2]}, nil
}

const operatorPurchaseColumns = `p.provider_key, p.order_id, p.account_id, p.character_id,
	p.product_key, p.amount::text, p.currency, p.gold, p.item_key, p.quantity, p.recorded_at`

func (p *OperatorPurchase) fields() []any {
	return []any{&p.Provider, &p.Order, &p.Account, &p.Character, &p.Product, &p.Amount, &p.Currency,
		&p.Gold, &p.Item.Key, &p.Item.Quantity, &p.RecordedAt}
}

func (s *Purchases) List(ctx context.Context, filter PurchaseFilter, cursor string, limit int) (OperatorPurchasePage, error) {
	if limit < 1 || limit > 100 || filter.Provider != "" && !keys.Valid(filter.Provider, 24) ||
		filter.Account != "" && !keys.Valid(filter.Account, 64) || filter.Order != "" && !keys.Valid(filter.Order, 64) ||
		filter.From != nil && filter.Until != nil && !filter.From.Before(*filter.Until) {
		return OperatorPurchasePage{}, postgres.ErrInvalid
	}
	after, err := filter.parseCursor(cursor)
	if err != nil {
		return OperatorPurchasePage{}, err
	}

	// All scopes query the retained receipt directly. Provider configuration
	// and account membership can change after the delivery was committed.
	query := `SELECT ` + operatorPurchaseColumns + ` FROM platform_purchases p WHERE TRUE`
	args := make([]any, 0, 9)
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if filter.Provider != "" {
		query += " AND p.provider_key = " + bind(filter.Provider)
	}
	if filter.Account != "" {
		query += " AND p.account_id = " + bind(filter.Account)
	}
	if filter.Order != "" {
		query += " AND p.order_id = " + bind(filter.Order)
	}
	if filter.From != nil {
		query += " AND p.recorded_at >= " + bind(postgres.CeilMicrosecond(*filter.From))
	}
	if filter.Until != nil {
		query += " AND p.recorded_at < " + bind(postgres.CeilMicrosecond(*filter.Until))
	}
	if after.provider != "" {
		query += ` AND (p.recorded_at, p.provider_key, p.order_id) < (` +
			bind(after.at) + ", " + bind(after.provider) + ", " + bind(after.order) + ")"
	}
	query += ` ORDER BY p.recorded_at DESC, p.provider_key DESC, p.order_id DESC LIMIT ` + bind(limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return OperatorPurchasePage{}, err
	}
	defer rows.Close()
	page := OperatorPurchasePage{Purchases: make([]OperatorPurchase, 0, limit)}
	for rows.Next() {
		if len(page.Purchases) == limit {
			page.Next = filter.cursor(page.Purchases[limit-1])
			break
		}
		var entry OperatorPurchase
		if err := rows.Scan(entry.fields()...); err != nil {
			return OperatorPurchasePage{}, err
		}
		page.Purchases = append(page.Purchases, entry)
	}
	return page, rows.Err()
}

func (s *Purchases) Detail(ctx context.Context, config SettlementProvider, order string) (OperatorPurchase, error) {
	provider := config.Key
	var entry OperatorPurchase
	var reversal PurchaseReversal
	var refund RefundRequest
	var confirmedAt, requestedAt, updatedAt *time.Time
	err := s.db.QueryRowContext(ctx, `SELECT `+operatorPurchaseColumns+`, COALESCE(l.id::text, ''),
			COALESCE(r.kind, ''), COALESCE(r.status, ''), r.confirmed_at, r.recovered_at,
			COALESCE(f.status, ''), f.requested_at, f.updated_at
		FROM platform_purchases p LEFT JOIN asset_ledger l ON l.character_id = p.character_id AND l.source = 'purchase'
			AND l.receipt_id = p.provider_key || '/' || p.order_id
		LEFT JOIN platform_purchase_reversals r ON r.provider_key = p.provider_key AND r.order_id = p.order_id
		LEFT JOIN platform_refund_requests f ON f.provider_key = p.provider_key AND f.order_id = p.order_id
		WHERE p.provider_key = $1 AND p.order_id = $2`, provider, order).Scan(append(entry.fields(), &entry.LedgerID,
		&reversal.Kind, &reversal.Status, &confirmedAt, &reversal.RecoveredAt, &refund.Status, &requestedAt, &updatedAt)...)
	if postgres.IsMissing(err) {
		return OperatorPurchase{}, postgres.ErrNotFound
	}
	if err != nil {
		return OperatorPurchase{}, err
	}
	if confirmedAt != nil {
		reversal.ConfirmedAt = *confirmedAt
		entry.Reversal = &reversal
	}
	if requestedAt != nil {
		refund.RequestedAt, refund.UpdatedAt = *requestedAt, *updatedAt
		entry.Refund = &refund
	}
	entry.CanReconcile = config.OrderVerifier != nil || entry.Reversal != nil
	entry.CanRefund = config.RefundRequester != nil && config.OrderVerifier != nil && entry.Reversal == nil &&
		(entry.Refund == nil || entry.Refund.Status == RefundDeclined || entry.Refund.Status == RefundEvidenceMismatch)
	return entry, nil
}
