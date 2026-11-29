package backend

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/commerce"
)

type steamSettlementOrder struct {
	OrderID         json.Number           `json:"orderid"`
	TransactionID   json.Number           `json:"transid"`
	SteamID         json.Number           `json:"steamid"`
	AgreementID     json.Number           `json:"agreementid"`
	AgreementStatus string                `json:"agreementstatus"`
	Status          string                `json:"status"`
	Currency        string                `json:"currency"`
	UpdatedAt       time.Time             `json:"time"`
	CreatedAt       time.Time             `json:"timecreated"`
	Items           []steamSettlementItem `json:"items"`
}

type steamSettlementItem struct {
	ID       json.Number `json:"itemid"`
	Quantity int         `json:"qty"`
	Amount   int64       `json:"amount"`
	Tax      int64       `json:"vat"`
	Status   string      `json:"itemstatus"`
}

func (r steamSettlementOrder) evidence() (VerifiedPurchase, PlatformOrderState, bool) {
	if !steamNumber(r.SteamID.String(), 64) || !commerce.ValidCurrency(r.Currency) || len(r.Items) != 1 {
		return VerifiedPurchase{}, "", false
	}
	item := r.Items[0]
	if !steamNumber(item.ID.String(), 32) || item.Quantity != 1 || item.Amount < 0 || item.Tax < 0 ||
		item.Amount > 1<<40 || item.Tax > 1<<40 || item.Amount+item.Tax == 0 {
		return VerifiedPurchase{}, "", false
	}
	var state PlatformOrderState
	switch r.Status {
	case "Succeeded":
		if item.Status == "Succeeded" {
			state = PlatformOrderPaid
		}
	case "PartialRefund":
		// Delivery represents one unit. Its own status must confirm reversal.
		state = steamReversalState(item.Status)
	default:
		state = steamReversalState(r.Status)
	}
	proof := VerifiedPurchase{Order: r.OrderID.String(), ExternalAccountID: r.SteamID.String(),
		Product: item.ID.String(), Currency: r.Currency, Amount: item.Amount + item.Tax}
	return proof, state, state != ""
}

func (s *SteamVerifier) PullPlatformSettlement(ctx context.Context, since time.Time) (PlatformSettlementPage, error) {
	var body struct {
		Response struct {
			Result string `json:"result"`
			Params *struct {
				Count  *int                   `json:"count"`
				Orders []steamSettlementOrder `json:"orders"`
			} `json:"params"`
		} `json:"response"`
	}
	err := s.requestJSON(ctx, http.MethodGet, s.transactionPath("GetReport/v5"), url.Values{
		"type": {"SETTLEMENT"}, "time": {since.UTC().Truncate(time.Second).Format(time.RFC3339)}, "maxresults": {strconv.Itoa(commerce.MaxReportEntries)},
	}, 8<<20, &body)
	params := body.Response.Params
	if err != nil || body.Response.Result != "OK" || params == nil ||
		(params.Count != nil && *params.Count != len(params.Orders)) {
		return PlatformSettlementPage{}, errPlatformUnavailable
	}
	page := PlatformSettlementPage{Entries: make([]PlatformSettlementEntry, 0, len(params.Orders))}
	for _, row := range params.Orders {
		if !steamNumber(row.TransactionID.String(), 64) || row.UpdatedAt.IsZero() {
			return PlatformSettlementPage{}, errPlatformUnavailable
		}
		page.Entries = append(page.Entries, row.settlementEntry())
	}
	return page, nil
}

func (r steamSettlementOrder) settlementEntry() PlatformSettlementEntry {
	entry := PlatformSettlementEntry{TransactionID: r.TransactionID.String(), Status: r.Status, UpdatedAt: r.UpdatedAt}
	if steamNumber(r.OrderID.String(), 64) {
		entry.OrderID = r.OrderID.String()
	}
	if steamNumber(r.AgreementID.String(), 64) {
		entry.SubscriptionID = r.AgreementID.String()
	}
	proof, state, ok := r.evidence()
	if entry.SubscriptionID != "" {
		if status := steamAgreementStatus(r.AgreementStatus); status != "" && steamNumber(r.SteamID.String(), 64) {
			var product string
			if len(r.Items) == 1 && steamNumber(r.Items[0].ID.String(), 32) {
				product = r.Items[0].ID.String()
			}
			entry.Agreement = &VerifiedSubscriptionAgreement{SubscriptionID: entry.SubscriptionID, Product: product,
				ExternalAccountID: r.SteamID.String(), Status: status, UpdatedAt: r.UpdatedAt}
		}
		if ok && !r.CreatedAt.IsZero() {
			entry.Payment = &VerifiedSubscriptionPayment{SubscriptionID: entry.SubscriptionID, TransactionID: entry.TransactionID,
				Product: proof.Product, Currency: proof.Currency, ExternalAccountID: proof.ExternalAccountID, Amount: proof.Amount,
				PeriodStart: r.CreatedAt, UpdatedAt: r.UpdatedAt, State: state}
			return entry
		}
	} else if ok && entry.OrderID != "" && (r.AgreementID == "" || r.AgreementID == "0") {
		entry.Order = &VerifiedPlatformOrder{Purchase: proof, State: state}
		return entry
	}
	switch r.Status {
	case "Init", "Approved", "Failed":
		// Pending or failed payments never establish a paid period.
	default:
		entry.Unsupported = true
	}
	return entry
}

func steamAgreementStatus(value string) PlatformSubscriptionStatus {
	switch strings.ToLower(value) {
	case "active":
		return PlatformSubscriptionActive
	case "canceled":
		return PlatformSubscriptionCanceled
	case "processing":
		return PlatformSubscriptionProcessing
	default:
		return ""
	}
}

type steamAgreementInfo struct {
	ID     json.Number `json:"agreementid"`
	Item   json.Number `json:"itemid"`
	Status string      `json:"status"`
}

func (s *SteamVerifier) VerifySubscriptionAgreement(ctx context.Context, external, subscription string) (VerifiedSubscriptionAgreement, error) {
	if !steamNumber(external, 64) || !steamNumber(subscription, 64) {
		return VerifiedSubscriptionAgreement{}, ErrInvalid
	}
	at := time.Now().UTC()
	var body struct {
		Response struct {
			Result string `json:"result"`
			Params struct {
				Agreements json.RawMessage `json:"agreements"`
			} `json:"params"`
		} `json:"response"`
	}
	if err := s.request(ctx, s.transactionPath("GetUserAgreementInfo/v2"), url.Values{"steamid": {external}}, &body); err != nil {
		return VerifiedSubscriptionAgreement{}, err
	}
	var agreements []steamAgreementInfo
	if body.Response.Result != "OK" || len(body.Response.Params.Agreements) == 0 {
		return VerifiedSubscriptionAgreement{}, errPlatformUnavailable
	}
	if err := json.Unmarshal(body.Response.Params.Agreements, &agreements); err != nil {
		var grouped struct {
			Agreement []steamAgreementInfo `json:"agreement"`
		}
		if json.Unmarshal(body.Response.Params.Agreements, &grouped) != nil {
			return VerifiedSubscriptionAgreement{}, errPlatformUnavailable
		}
		agreements = grouped.Agreement
	}
	var found VerifiedSubscriptionAgreement
	for _, info := range agreements {
		if info.ID.String() != subscription {
			continue
		}
		status := steamAgreementStatus(info.Status)
		if status == "" || !steamNumber(info.Item.String(), 32) {
			return VerifiedSubscriptionAgreement{}, errPlatformUnavailable
		}
		if found.SubscriptionID != "" && (found.Product != info.Item.String() || found.Status != status) {
			return VerifiedSubscriptionAgreement{}, errPlatformUnavailable
		}
		found = VerifiedSubscriptionAgreement{SubscriptionID: subscription, ExternalAccountID: external,
			Product: info.Item.String(), Status: status, UpdatedAt: at}
	}
	if found.SubscriptionID != "" {
		return found, nil
	}
	return VerifiedSubscriptionAgreement{}, ErrNotFound
}

type steamMutationResponse struct {
	Response struct {
		Result string `json:"result"`
		Params struct {
			OrderID       json.Number `json:"orderid"`
			TransactionID json.Number `json:"transid"`
			AgreementID   json.Number `json:"agreementid"`
		} `json:"params"`
		Error struct {
			Code json.Number `json:"errorcode"`
		} `json:"error"`
	} `json:"response"`
}

func (s *SteamVerifier) CancelSubscriptionAgreement(ctx context.Context, external, subscription string) error {
	if !steamNumber(external, 64) || !steamNumber(subscription, 64) {
		return ErrInvalid
	}
	var body steamMutationResponse
	err := s.requestJSON(ctx, http.MethodPost, s.transactionPath("CancelAgreement/v1"),
		url.Values{"steamid": {external}, "agreementid": {subscription}}, 64<<10, &body)
	if err != nil || body.Response.Result != "OK" || body.Response.Params.AgreementID.String() != subscription {
		return errPlatformUnavailable
	}
	return nil
}

func (s *SteamVerifier) RequestRefund(ctx context.Context, order string) error {
	if !steamNumber(order, 64) {
		return errPlatformRefundDeclined
	}
	var body steamMutationResponse
	err := s.requestJSON(ctx, http.MethodPost, s.transactionPath("RefundTxn/v2"), url.Values{"orderid": {order}}, 64<<10, &body)
	if err != nil {
		return err
	}
	if body.Response.Result == "Failure" && body.Response.Error.Code.String() == "3" {
		return errPlatformRefundDeclined
	}
	if body.Response.Result != "OK" || body.Response.Params.OrderID.String() != order ||
		!steamNumber(body.Response.Params.TransactionID.String(), 64) {
		return errPlatformUnavailable
	}
	return nil
}
