package backend

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSteamSettlementSeparatesPaidTermsAndAgreementStatus(t *testing.T) {
	const owner = "76561197972751825"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/ISteamMicroTxn/GetReport/v5/" ||
			r.URL.Query().Get("type") != "SETTLEMENT" || r.URL.Query().Get("time") != "2024-02-01T00:00:00Z" ||
			r.URL.Query().Get("appid") != "481" {
			t.Errorf("unexpected settlement request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"response":{"result":"OK","params":{"count":4,"orders":[
			{"orderid":"0","transid":"18446744073709551615","steamid":%[1]q,"agreementid":"50","agreementstatus":"Active",
			 "currency":"USD","status":"Succeeded","timecreated":"2024-02-01T00:00:00Z","time":"2024-02-01T00:01:00Z",
			 "items":[{"itemid":7,"qty":1,"amount":180,"vat":19,"itemstatus":"Succeeded"}]},
			{"orderid":"0","transid":"51","steamid":%[1]q,"agreementid":"50","agreementstatus":"Canceled",
			 "status":"Failed","time":"2024-02-01T00:02:00Z"},
			{"orderid":"52","transid":"53","steamid":%[1]q,"currency":"USD","status":"PartialRefund","time":"2024-02-01T00:03:00Z",
			 "items":[{"itemid":8,"qty":1,"amount":90,"vat":9,"itemstatus":"Refunded"}]},
			{"orderid":"54","transid":"55","steamid":%[1]q,"currency":"USD","status":"PartialRefund","time":"2024-02-01T00:04:00Z",
			 "items":[{"itemid":8,"qty":1,"amount":90,"vat":9,"itemstatus":"Succeeded"}]}]}}}`, owner)
	}))
	defer server.Close()
	steam, _ := NewSteamVerifier("481", "fixture-key")
	steam.base = server.URL
	page, err := steam.PullPlatformSettlement(t.Context(), time.Date(2024, 2, 1, 0, 0, 0, 50, time.UTC))
	if err != nil || len(page.Entries) != 4 {
		t.Fatalf("settlement page: %+v %v", page, err)
	}
	payment := page.Entries[0].Payment
	agreement := page.Entries[1].Agreement
	if payment == nil || payment.TransactionID != "18446744073709551615" || payment.Amount != 199 ||
		payment.State != PlatformOrderPaid || payment.Product != "7" || page.Entries[0].Order != nil ||
		agreement == nil || agreement.Status != PlatformSubscriptionCanceled || page.Entries[1].Payment != nil ||
		page.Entries[2].Order == nil || page.Entries[2].Order.State != PlatformOrderRefunded ||
		!page.Entries[3].Unsupported || page.Entries[3].Order != nil {
		t.Fatalf("unexpected authoritative classification: %+v", page.Entries)
	}
}

func TestSteamCommerceMutationsRequireMatchingReceipts(t *testing.T) {
	const owner = "76561197972751825"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("key") != "fixture-key" || r.Form.Get("appid") != "481" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/ISteamMicroTxnSandbox/GetUserAgreementInfo/v2/":
			if r.Method != "GET" || r.Form.Get("steamid") != owner {
				t.Error("invalid agreement read")
			}
			fmt.Fprint(w, `{"response":{"result":"OK","params":{"agreements":{"agreement":[{"agreementid":"40","itemid":9,"status":"Canceled"}]}}}}`)
		case "/ISteamMicroTxnSandbox/CancelAgreement/v1/":
			if r.Method != "POST" || r.Form.Get("steamid") != owner {
				t.Error("invalid agreement mutation")
			}
			fmt.Fprint(w, `{"response":{"result":"OK","params":{"agreementid":"40"}}}`)
		case "/ISteamMicroTxnSandbox/RefundTxn/v2/":
			if r.Method != "POST" || r.URL.RawQuery != "" {
				t.Error("invalid refund request")
			}
			switch r.Form.Get("orderid") {
			case "42":
				fmt.Fprint(w, `{"response":{"result":"OK","params":{"orderid":"42","transid":"43"}}}`)
			case "43":
				fmt.Fprint(w, `{"response":{"result":"Failure","error":{"errorcode":3}}}`)
			default:
				fmt.Fprint(w, `{"response":{"result":"OK","params":{"orderid":"42","transid":"43"}}}`)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	steam, _ := NewSteamVerifierForEnvironment("481", "fixture-key", true)
	steam.base = server.URL
	ctx := t.Context()
	agreement, err := steam.VerifySubscriptionAgreement(ctx, owner, "40")
	if err != nil || agreement.Status != PlatformSubscriptionCanceled || agreement.Product != "9" {
		t.Fatalf("agreement %+v %v", agreement, err)
	}
	if err := steam.CancelSubscriptionAgreement(ctx, owner, "40"); err != nil {
		t.Fatal(err)
	}
	if err := steam.CancelSubscriptionAgreement(ctx, owner, "41"); !errors.Is(err, errPlatformUnavailable) {
		t.Fatalf("mismatched agreement acknowledged: %v", err)
	}
	if err := steam.RequestRefund(ctx, "42"); err != nil {
		t.Fatal(err)
	}
	if err := steam.RequestRefund(ctx, "43"); !errors.Is(err, errPlatformRefundDeclined) {
		t.Fatalf("rejected refund: %v", err)
	}
	if err := steam.RequestRefund(ctx, "44"); !errors.Is(err, errPlatformUnavailable) {
		t.Fatalf("mismatched refund acknowledged: %v", err)
	}
}
