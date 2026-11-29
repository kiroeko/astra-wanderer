package backend

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const SteamTicketIdentity = "astra-wanderer"

type SteamVerifier struct {
	appID string
	key   string
	base  string
	http  *http.Client
}

func NewSteamVerifier(appID, key string) (*SteamVerifier, error) {
	id, err := strconv.ParseUint(appID, 10, 32)
	if err != nil || id == 0 || !ValidKey(key, 128) {
		return nil, ErrInvalid
	}
	return &SteamVerifier{appID: strconv.FormatUint(id, 10), key: key, base: "https://partner.steam-api.com",
		http: &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}}}, nil
}

func (s *SteamVerifier) request(ctx context.Context, path string, params url.Values, response any) error {
	params.Set("appid", s.appID)
	params.Set("key", s.key)
	params.Set("format", "json")
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path+"?"+params.Encode(), nil)
	if err != nil {
		return errPlatformUnavailable
	}
	result, err := s.http.Do(request)
	if err != nil {
		return errPlatformUnavailable
	}
	defer result.Body.Close()
	if result.StatusCode != http.StatusOK {
		return errPlatformUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(result.Body, 65_537))
	if err != nil || len(data) > 65_536 || json.Unmarshal(data, response) != nil {
		return errPlatformUnavailable
	}
	return nil
}

func (s *SteamVerifier) VerifyIdentity(ctx context.Context, ticket string) (string, error) {
	if len(ticket) == 0 || len(ticket) > 8192 {
		return "", ErrInvalid
	}
	if _, err := hex.DecodeString(ticket); err != nil {
		return "", ErrInvalid
	}
	var data struct {
		Response struct {
			Error  *json.RawMessage `json:"error"`
			Params struct {
				SteamID         json.Number `json:"steamid"`
				Result          string      `json:"result"`
				PublisherBanned bool        `json:"publisherbanned"`
			} `json:"params"`
		} `json:"response"`
	}
	if err := s.request(ctx, "/ISteamUserAuth/AuthenticateUserTicket/v1/", url.Values{
		"ticket": {ticket}, "identity": {SteamTicketIdentity},
	}, &data); err != nil {
		return "", err
	}
	result := data.Response.Params
	if data.Response.Error != nil || result.PublisherBanned || result.Result != "" && result.Result != "OK" ||
		!steamNumber(result.SteamID.String(), 64) {
		return "", ErrUnauthorized
	}
	return result.SteamID.String(), nil
}

func (s *SteamVerifier) VerifyPurchase(ctx context.Context, order string) (VerifiedPurchase, error) {
	result, err := s.VerifyOrder(ctx, order)
	if err != nil {
		return VerifiedPurchase{}, err
	}
	if result.State != PlatformOrderPaid {
		return VerifiedPurchase{}, ErrForbidden
	}
	return result.Purchase, nil
}

func (s *SteamVerifier) VerifyOrder(ctx context.Context, order string) (VerifiedPlatformOrder, error) {
	if !steamNumber(order, 64) {
		return VerifiedPlatformOrder{}, ErrInvalid
	}
	var data struct {
		Response struct {
			Result string `json:"result"`
			Params struct {
				OrderID  json.Number `json:"orderid"`
				SteamID  json.Number `json:"steamid"`
				Status   string      `json:"status"`
				Currency string      `json:"currency"`
				Items    []struct {
					ID       json.Number `json:"itemid"`
					Quantity int         `json:"qty"`
					Amount   int64       `json:"amount"`
					Tax      int64       `json:"vat"`
					Status   string      `json:"itemstatus"`
				} `json:"items"`
			} `json:"params"`
		} `json:"response"`
	}
	if err := s.request(ctx, "/ISteamMicroTxn/QueryTxn/v3/", url.Values{"orderid": {order}}, &data); err != nil {
		return VerifiedPlatformOrder{}, err
	}
	receipt := data.Response.Params
	if data.Response.Result != "OK" || receipt.OrderID.String() != order ||
		!steamNumber(receipt.SteamID.String(), 64) || !validCurrency(receipt.Currency) || len(receipt.Items) != 1 {
		return VerifiedPlatformOrder{}, ErrForbidden
	}
	item := receipt.Items[0]
	if !steamNumber(item.ID.String(), 32) || item.Quantity != 1 ||
		item.Amount < 0 || item.Tax < 0 || item.Amount > 1<<40 || item.Tax > 1<<40 {
		return VerifiedPlatformOrder{}, ErrForbidden
	}
	var state PlatformOrderState
	switch receipt.Status {
	case "Succeeded":
		if item.Status == "Succeeded" {
			state = PlatformOrderPaid
		}
	case "PartialRefund":
		// A single unit is the complete delivery. Its own status must confirm reversal.
		state = steamReversalState(item.Status)
	default:
		state = steamReversalState(receipt.Status)
	}
	if state == "" {
		return VerifiedPlatformOrder{}, ErrForbidden
	}
	purchase := VerifiedPurchase{Order: order, ExternalAccountID: receipt.SteamID.String(), Product: item.ID.String(),
		Currency: receipt.Currency, Amount: item.Amount + item.Tax}
	return VerifiedPlatformOrder{Purchase: purchase, State: state}, nil
}

func steamReversalState(status string) PlatformOrderState {
	switch status {
	case "Refunded":
		return PlatformOrderRefunded
	case "Chargedback", "RefundedSuspectedFraud", "RefundedFriendlyFraud":
		return PlatformOrderChargedBack
	default:
		return ""
	}
}

func steamNumber(value string, bits int) bool {
	number, err := strconv.ParseUint(value, 10, bits)
	return err == nil && number > 0 && value == strconv.FormatUint(number, 10)
}
