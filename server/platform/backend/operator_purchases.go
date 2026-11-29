package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type operatorPurchase struct {
	Provider     string                    `json:"provider"`
	Order        string                    `json:"order_id"`
	Account      string                    `json:"account_id"`
	Character    string                    `json:"character_id"`
	Product      string                    `json:"product"`
	Amount       string                    `json:"amount"`
	Currency     string                    `json:"currency"`
	Gold         int64                     `json:"gold"`
	Item         ItemStack                 `json:"item"`
	RecordedAt   time.Time                 `json:"recorded_at"`
	LedgerID     string                    `json:"ledger_id,omitempty"`
	CanReconcile bool                      `json:"reconciliation_available,omitempty"`
	Reversal     *platformPurchaseReversal `json:"reversal,omitempty"`
	CanRefund    bool                      `json:"refund_available,omitempty"`
	Refund       *platformRefundRequest    `json:"refund_request,omitempty"`
}

type operatorPurchasePage struct {
	Purchases []operatorPurchase `json:"purchases"`
	Next      string             `json:"next,omitempty"`
}

type purchaseFilter struct {
	provider, account, order string
	from, until              *time.Time
}

type purchasePosition struct {
	at              time.Time
	provider, order string
}

func (f purchaseFilter) cursorScope() [sha256.Size]byte {
	dateKey := func(bound *time.Time) string {
		if bound == nil {
			return ""
		}
		return bound.Format(time.RFC3339Nano)
	}
	return sha256.Sum256([]byte(strings.Join([]string{
		"platform-purchases", f.provider, f.account, f.order, dateKey(f.from), dateKey(f.until),
	}, "|")))
}

func (f purchaseFilter) cursor(entry operatorPurchase) string {
	scope := f.cursorScope()
	value := strings.Join([]string{entry.RecordedAt.UTC().Format(time.RFC3339Nano), entry.Provider, entry.Order}, "|")
	return base64.RawURLEncoding.EncodeToString(append(scope[:], value...))
}

func (f purchaseFilter) parseCursor(cursor string) (purchasePosition, error) {
	var position purchasePosition
	const maxCursorBytes = sha256.Size + len("2006-01-02T15:04:05.999999999Z") + 24 + 64 + 2
	codec := base64.RawURLEncoding.Strict()
	if cursor == "" {
		return position, nil
	}
	if len(cursor) > codec.EncodedLen(maxCursorBytes) {
		return position, ErrInvalid
	}
	data, err := codec.DecodeString(cursor)
	scope := f.cursorScope()
	if err != nil || len(data) <= sha256.Size || codec.EncodeToString(data) != cursor || !bytes.Equal(data[:sha256.Size], scope[:]) {
		return position, ErrInvalid
	}
	parts := strings.Split(string(data[sha256.Size:]), "|")
	if len(parts) != 3 || !ValidKey(parts[1], 24) || !ValidKey(parts[2], 64) {
		return position, ErrInvalid
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil || parts[0] != at.UTC().Format(time.RFC3339Nano) {
		return position, ErrInvalid
	}
	return purchasePosition{at: at, provider: parts[1], order: parts[2]}, nil
}

func parseOperatorDate(raw string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, ErrInvalid
	}
	at = at.UTC()
	return &at, nil
}

// PostgreSQL stores receipts on microsecond boundaries. The smallest
// representable instant at or after the filter preserves both >= and <.
func operatorDateBound(at time.Time) time.Time {
	floor := at.Truncate(time.Microsecond)
	if at.Equal(floor) {
		return floor
	}
	return floor.Add(time.Microsecond)
}

func (a *API) registerOperatorPurchaseRoutes() {
	const path = "/v1/admin/platform-purchases"
	a.operator("GET "+path, "purchases.read", a.listOperatorPurchases)
	a.operator("GET "+path+"/{provider}/{order}", "purchases.read", a.operatorPurchaseDetail)
	a.operator("POST "+path+"/{provider}/{order}/reconcile", reconcilePlatformPurchasePermission, a.reconcileOperatorPlatformPurchase)
	a.operator("POST "+path+"/{provider}/{order}/refund", refundPlatformPurchasePermission, a.requestOperatorPlatformRefund)
}

func (a *API) listOperatorPurchases(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query, limit, err := keysetPageQuery(r, "provider", "account_id", "order_id", "from", "until")
	if err != nil {
		return err
	}
	filter := purchaseFilter{provider: query.Get("provider"), account: query.Get("account_id"), order: query.Get("order_id")}
	if filter.provider != "" && !ValidKey(filter.provider, 24) ||
		filter.account != "" && !ValidKey(filter.account, 64) || filter.order != "" && !ValidKey(filter.order, 64) {
		return ErrInvalid
	}
	if filter.from, err = parseOperatorDate(query.Get("from")); err != nil {
		return err
	}
	if filter.until, err = parseOperatorDate(query.Get("until")); err != nil {
		return err
	}
	if filter.from != nil && filter.until != nil && !filter.from.Before(*filter.until) {
		return ErrInvalid
	}
	after, err := filter.parseCursor(query.Get("after"))
	if err != nil {
		return err
	}
	page, err := a.store.readOperatorPurchases(r.Context(), filter, after, limit)
	return Respond(w, page, err)
}

const operatorPurchaseColumns = `p.provider_key, p.order_id, p.account_id, p.character_id,
	p.product_key, p.amount::text, p.currency, p.gold, p.item_key, p.quantity, p.recorded_at`

func (p *operatorPurchase) fields() []any {
	return []any{&p.Provider, &p.Order, &p.Account, &p.Character, &p.Product, &p.Amount, &p.Currency,
		&p.Gold, &p.Item.Key, &p.Item.Quantity, &p.RecordedAt}
}

func (s *Store) readOperatorPurchases(ctx context.Context, filter purchaseFilter, after purchasePosition, limit int) (operatorPurchasePage, error) {
	// All scopes query the retained receipt directly. Provider configuration
	// and account membership can change after the delivery was committed.
	query := `SELECT ` + operatorPurchaseColumns + ` FROM platform_purchases p WHERE TRUE`
	args := make([]any, 0, 9)
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if filter.provider != "" {
		query += " AND p.provider_key = " + bind(filter.provider)
	}
	if filter.account != "" {
		query += " AND p.account_id = " + bind(filter.account)
	}
	if filter.order != "" {
		query += " AND p.order_id = " + bind(filter.order)
	}
	if filter.from != nil {
		query += " AND p.recorded_at >= " + bind(operatorDateBound(*filter.from))
	}
	if filter.until != nil {
		query += " AND p.recorded_at < " + bind(operatorDateBound(*filter.until))
	}
	if after.provider != "" {
		query += ` AND (p.recorded_at, p.provider_key, p.order_id) < (` +
			bind(after.at) + ", " + bind(after.provider) + ", " + bind(after.order) + ")"
	}
	query += ` ORDER BY p.recorded_at DESC, p.provider_key DESC, p.order_id DESC LIMIT ` + bind(limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return operatorPurchasePage{}, err
	}
	defer rows.Close()
	page := operatorPurchasePage{Purchases: make([]operatorPurchase, 0, limit)}
	for rows.Next() {
		if len(page.Purchases) == limit {
			page.Next = filter.cursor(page.Purchases[limit-1])
			break
		}
		var entry operatorPurchase
		if err := rows.Scan(entry.fields()...); err != nil {
			return operatorPurchasePage{}, err
		}
		page.Purchases = append(page.Purchases, entry)
	}
	return page, rows.Err()
}

func (a *API) operatorPurchaseDetail(w http.ResponseWriter, r *http.Request, _ Identity) error {
	provider, order := r.PathValue("provider"), r.PathValue("order")
	if !ValidKey(provider, 24) || !ValidKey(order, 64) || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	var entry operatorPurchase
	var reversal platformPurchaseReversal
	var refund platformRefundRequest
	var confirmedAt, requestedAt, updatedAt *time.Time
	err := a.store.db.QueryRowContext(r.Context(), `SELECT `+operatorPurchaseColumns+`, COALESCE(l.id::text, ''),
			COALESCE(r.kind, ''), COALESCE(r.status, ''), r.confirmed_at, r.recovered_at,
			COALESCE(f.status, ''), f.requested_at, f.updated_at
		FROM platform_purchases p LEFT JOIN asset_ledger l ON l.character_id = p.character_id AND l.source = 'purchase'
			AND l.receipt_id = p.provider_key || '/' || p.order_id
		LEFT JOIN platform_purchase_reversals r ON r.provider_key = p.provider_key AND r.order_id = p.order_id
		LEFT JOIN platform_refund_requests f ON f.provider_key = p.provider_key AND f.order_id = p.order_id
		WHERE p.provider_key = $1 AND p.order_id = $2`, provider, order).Scan(append(entry.fields(), &entry.LedgerID,
		&reversal.Kind, &reversal.Status, &confirmedAt, &reversal.RecoveredAt, &refund.Status, &requestedAt, &updatedAt)...)
	if IsMissing(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if confirmedAt != nil {
		reversal.ConfirmedAt = *confirmedAt
		entry.Reversal = &reversal
	}
	if requestedAt != nil {
		refund.RequestedAt, refund.UpdatedAt = *requestedAt, *updatedAt
		entry.Refund = &refund
	}
	config := a.platforms[provider]
	entry.CanReconcile = config.OrderVerifier != nil || entry.Reversal != nil
	entry.CanRefund = config.RefundRequester != nil && config.OrderVerifier != nil && entry.Reversal == nil &&
		(entry.Refund == nil || entry.Refund.Status == platformRefundDeclined || entry.Refund.Status == platformRefundEvidenceMismatch)
	return Respond(w, entry, nil)
}
