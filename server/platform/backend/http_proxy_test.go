package backend

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestAuthClientAddress(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("192.0.2.10/32"), netip.MustParsePrefix("2001:db8::1/128")}
	for _, test := range []struct {
		name, remote string
		forwarded    []string
		want         string
	}{
		{"direct", "198.51.100.1:80", []string{"203.0.113.81"}, "198.51.100.1"},
		{"trusted proxy", "192.0.2.10:80", []string{"203.0.113.81"}, "203.0.113.81"},
		{"trusted chain", "192.0.2.10:80", []string{"spoofed, 203.0.113.81", "2001:db8::1"}, "203.0.113.81"},
		{"nearest untrusted", "[2001:db8::1]:80", []string{"203.0.113.82, ::ffff:203.0.113.81"}, "203.0.113.81"},
		{"bad hop", "192.0.2.10:80", []string{"203.0.113.81, malformed"}, "192.0.2.10"},
		{"no header", "192.0.2.10:80", nil, "192.0.2.10"},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/sessions", nil)
			req.RemoteAddr = test.remote
			for _, header := range test.forwarded {
				req.Header.Add("X-Forwarded-For", header)
			}
			if got := authClientAddress(req, trusted); got != test.want {
				t.Fatalf("rate limit key %q, want %q", got, test.want)
			}
		})
	}
}

func TestAuthRateLimitSeparatesClientsBehindTrustedProxy(t *testing.T) {
	api := API{trustedProxyCIDRs: []netip.Prefix{netip.MustParsePrefix("192.0.2.10/32")}}
	endpoint := api.rateAuth(func(http.ResponseWriter, *http.Request) error { return nil })
	send := func(derivedAddress string) error {
		req := httptest.NewRequest(http.MethodPost, "/v1/sessions", nil)
		req.RemoteAddr = "192.0.2.10:443"
		req.Header.Set("X-Forwarded-For", derivedAddress)
		return endpoint(httptest.NewRecorder(), req)
	}
	for range 30 {
		if err := send("203.0.113.81"); err != nil {
			t.Fatal(err)
		}
	}
	if err := send("198.51.100.1, 203.0.113.81"); !errors.Is(err, errRateLimited) {
		t.Fatalf("the limited client could evade its budget: %v", err)
	}
	if err := send("203.0.113.82"); err != nil {
		t.Fatalf("a separate client shared the depleted budget: %v", err)
	}
}
