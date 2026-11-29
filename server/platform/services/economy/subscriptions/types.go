package subscriptions

import (
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// Plan is the configured price and account-level entitlement for a provider SKU.
type Plan struct {
	Currency    string `json:"currency"`
	Amount      int64  `json:"amount"`
	Entitlement string `json:"entitlement"`
	Period      string `json:"period"`
	Frequency   int    `json:"frequency"`
}

func (p Plan) Valid() bool {
	if p.Amount <= 0 || !validCurrency(p.Currency) ||
		!keys.Valid(p.Entitlement, 64) || p.Frequency < 1 {
		return false
	}
	switch p.Period {
	case "day":
		return p.Frequency <= 366
	case "week":
		return p.Frequency <= 52
	case "month":
		return p.Frequency <= 24
	case "year":
		return p.Frequency <= 5
	default:
		return false
	}
}

func validCurrency(currency string) bool {
	return len(currency) == 3 && strings.IndexFunc(currency, func(r rune) bool { return r < 'A' || r > 'Z' }) == -1
}

func validEvidenceTime(at time.Time) bool {
	return at.Year() >= 2000 && !at.After(time.Now().UTC().Add(15*time.Minute))
}

// End returns the exclusive UTC end of a paid interval that starts at start.
// A month or year ending in a shorter month is clipped to its last day.
func (p Plan) End(start time.Time) time.Time {
	start = start.UTC()
	switch p.Period {
	case "day":
		return start.AddDate(0, 0, p.Frequency)
	case "week":
		return start.AddDate(0, 0, p.Frequency*7)
	case "month", "year":
		y, m, day := start.Date()
		months := p.Frequency
		if p.Period == "year" {
			months *= 12
		}
		month := time.Date(y, m+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
		last := month.AddDate(0, 1, -1).Day()
		return time.Date(month.Year(), month.Month(), min(day, last), start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), time.UTC)
	default:
		return time.Time{}
	}
}

type AgreementStatus string

const (
	AgreementUnknown    AgreementStatus = "unknown"
	AgreementActive     AgreementStatus = "active"
	AgreementCanceled   AgreementStatus = "canceled"
	AgreementProcessing AgreementStatus = "processing"
)

func (s AgreementStatus) Rank() int {
	switch s {
	case AgreementProcessing:
		return 1
	case AgreementActive:
		return 2
	case AgreementCanceled:
		return 3
	default:
		return 0
	}
}

type PaymentState string

const (
	PaymentPaid        PaymentState = "paid"
	PaymentRefunded    PaymentState = "refund"
	PaymentChargedBack PaymentState = "chargeback"
)

func (s PaymentState) Rank() int {
	switch s {
	case PaymentPaid:
		return 1
	case PaymentRefunded:
		return 2
	case PaymentChargedBack:
		return 3
	default:
		return 0
	}
}

// Account subscription status is derived from billing status and paid intervals.
type State string

const (
	StatePending  State = "pending"
	StateActive   State = "active"
	StateCanceled State = "canceled"
	StateExpired  State = "expired"
	StateRevoked  State = "revoked"
)

func (s State) Valid() bool {
	return s == StatePending || s == StateActive || s == StateCanceled || s == StateExpired || s == StateRevoked
}

type View struct {
	Provider           string          `json:"provider"`
	SubscriptionID     string          `json:"subscription_id"`
	AccountID          string          `json:"account_id"`
	Product            string          `json:"product"`
	Currency           string          `json:"currency"`
	Amount             string          `json:"amount"`
	Entitlement        string          `json:"entitlement"`
	Status             State           `json:"status"`
	BillingStatus      AgreementStatus `json:"billing_status"`
	Entitled           bool            `json:"entitled"`
	CurrentPeriodStart *time.Time      `json:"current_period_start,omitempty"`
	CurrentPeriodEnd   *time.Time      `json:"current_period_end,omitempty"`
	UpdatedAt          time.Time       `json:"updated_at"`
	CreatedAt          time.Time       `json:"created_at"`
}

type Payment struct {
	TransactionID string       `json:"transaction_id"`
	State         PaymentState `json:"state"`
	PeriodStart   time.Time    `json:"period_start"`
	PeriodEnd     time.Time    `json:"period_end"`
	UpdatedAt     time.Time    `json:"updated_at"`
}
