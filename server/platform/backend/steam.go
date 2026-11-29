package backend

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const SteamTicketIdentity = "astra-wanderer"

type SteamVerifier struct {
	appID   string
	key     string
	base    string
	http    *http.Client
	sandbox bool
}

func NewSteamVerifier(appID, key string) (*SteamVerifier, error) {
	return NewSteamVerifierForEnvironment(appID, key, false)
}

func NewSteamVerifierForEnvironment(appID, key string, sandbox bool) (*SteamVerifier, error) {
	id, err := strconv.ParseUint(appID, 10, 32)
	if err != nil || id == 0 || !ValidKey(key, 128) {
		return nil, ErrInvalid
	}
	return &SteamVerifier{appID: strconv.FormatUint(id, 10), key: key, base: "https://partner.steam-api.com", sandbox: sandbox,
		http: &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}}}, nil
}

func (s *SteamVerifier) transactionPath(method string) string {
	if s.sandbox {
		return "/ISteamMicroTxnSandbox/" + method + "/"
	}
	return "/ISteamMicroTxn/" + method + "/"
}

func (s *SteamVerifier) request(ctx context.Context, path string, params url.Values, response any) error {
	return s.requestJSON(ctx, http.MethodGet, path, params, 64<<10, response)
}

func (s *SteamVerifier) requestJSON(ctx context.Context, method, path string, params url.Values, limit int64, response any) error {
	params.Set("appid", s.appID)
	params.Set("key", s.key)
	params.Set("format", "json")
	var body io.Reader
	endpoint := s.base + path
	if method == http.MethodPost {
		body = strings.NewReader(params.Encode())
	} else {
		endpoint += "?" + params.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return errPlatformUnavailable
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	result, err := s.http.Do(request)
	if err != nil {
		return errPlatformUnavailable
	}
	defer result.Body.Close()
	if result.StatusCode != http.StatusOK {
		return errPlatformUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(result.Body, limit+1))
	if err != nil || int64(len(data)) > limit || json.Unmarshal(data, response) != nil {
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
			Result string               `json:"result"`
			Params steamSettlementOrder `json:"params"`
		} `json:"response"`
	}
	if err := s.request(ctx, s.transactionPath("QueryTxn/v3"), url.Values{"orderid": {order}}, &data); err != nil {
		return VerifiedPlatformOrder{}, err
	}
	receipt := data.Response.Params
	if data.Response.Result != "OK" || receipt.OrderID.String() != order ||
		(receipt.AgreementID != "" && receipt.AgreementID != "0") {
		return VerifiedPlatformOrder{}, ErrForbidden
	}
	purchase, state, ok := receipt.evidence()
	if !ok {
		return VerifiedPlatformOrder{}, ErrForbidden
	}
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
