package commerce

import (
	"context"

	orders "github.com/kiroeko/astra-wanderer/server/platform/services/economy/commerce"
)

// OrderVerifier reads merchant settlement status for a fulfilled order.
type OrderVerifier interface {
	VerifyOrder(context.Context, string) (VerifiedOrder, error)
}

type RefundRequester interface {
	RequestRefund(context.Context, string) error
}

type OrderState = orders.OrderState

const (
	OrderPaid        = orders.OrderPaid
	OrderRefunded    = orders.OrderRefunded
	OrderChargedBack = orders.OrderChargedBack
)

type VerifiedOrder = orders.OrderEvidence

type SettlementProvider struct {
	Key             string
	OrderVerifier   OrderVerifier
	RefundRequester RefundRequester
}
