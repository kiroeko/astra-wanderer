package commerce

import "context"

// OrderVerifier reads merchant settlement status for a fulfilled order.
type OrderVerifier interface {
	VerifyOrder(context.Context, string) (VerifiedOrder, error)
}

type RefundRequester interface {
	RequestRefund(context.Context, string) error
}

type OrderState string

const (
	OrderPaid        OrderState = "paid"
	OrderRefunded    OrderState = "refund"
	OrderChargedBack OrderState = "chargeback"
)

type VerifiedOrder struct {
	Purchase VerifiedPurchase
	State    OrderState
}

type SettlementProvider struct {
	Key             string
	OrderVerifier   OrderVerifier
	RefundRequester RefundRequester
}
