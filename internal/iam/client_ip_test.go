package iam

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestForwardedAddressesCountOnlyFromTrustedProxies(t *testing.T) {
	for _, tc := range []struct {
		name, trusted, peer string
		forwarded           []string
		want                string
	}{
		{"no proxies configured", "", "10.0.0.5:4000", []string{"1.1.1.1"}, "10.0.0.5"},
		{"direct caller makes up a client", "10.0.0.0/8", "203.0.113.9:4000", []string{"1.1.1.1"}, "203.0.113.9"},
		{"behind one proxy", "10.0.0.0/8", "10.0.0.5:4000", []string{"198.51.100.7"}, "198.51.100.7"},
		{"client adds an entry before the proxy", "10.0.0.0/8", "10.0.0.5:4000", []string{"1.1.1.1, 198.51.100.7"}, "198.51.100.7"},
		{"two proxies, one header each", "10.0.0.0/8, 192.0.2.1", "10.0.0.5:4000", []string{"1.1.1.1, 198.51.100.7", "192.0.2.1"}, "198.51.100.7"},
		{"no header", "10.0.0.0/8", "10.0.0.5:4000", nil, "10.0.0.5"},
		{"header is no address", "10.0.0.0/8", "10.0.0.5:4000", []string{"1.1.1.1, unknown"}, "10.0.0.5"},
		{"only proxies", "10.0.0.0/8", "10.0.0.5:4000", []string{"10.0.0.8"}, "10.0.0.8"},
		{"IPv6 and ports", "fd00::/8", "[fd00::1]:4000", []string{"[2001:db8::7]:5123"}, "2001:db8::7"},
		{"IPv4 in IPv6", "10.0.0.0/8", "[::ffff:10.0.0.5]:4000", []string{"198.51.100.7:80"}, "198.51.100.7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxies, err := ParseTrustedProxies(tc.trusted)
			if err != nil {
				t.Fatal(err)
			}
			h := NewHandler(&Service{TrustedProxies: proxies})
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tc.peer
			for _, f := range tc.forwarded {
				req.Header.Add("X-Forwarded-For", f)
			}
			var got string
			h.behindTrustedProxies(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = clientIP(r) })).ServeHTTP(httptest.NewRecorder(), req)
			if got != tc.want {
				t.Errorf("client = %q, want %q", got, tc.want)
			}
		})
	}
	for _, bad := range []string{"10.0.0.0/33", "proxy.internal"} {
		if _, err := ParseTrustedProxies(bad); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
}
