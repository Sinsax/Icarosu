package webui

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSameOriginNormalization(t *testing.T) {
	cases := []struct {
		name   string
		host   string
		origin string
		tls    bool
		want   bool
	}{
		{"http default port", "example.com", "http://example.com:80", false, true},
		{"https default port", "example.com:443", "https://example.com", true, true},
		{"case and trailing dot", "EXAMPLE.COM.", "http://example.com", false, true},
		{"different port", "example.com:8080", "http://example.com:8081", false, false},
		{"scheme mismatch", "example.com:443", "http://example.com", true, false},
		{"origin null", "example.com", "null", false, false},
		{"origin userinfo", "example.com", "http://user@example.com", false, false},
		{"origin path", "example.com", "http://example.com/", false, false},
		{"origin query", "example.com", "http://example.com?q=1", false, false},
		{"origin fragment", "example.com", "http://example.com#x", false, false},
		{"ipv6", "[::1]:8080", "http://[::1]:8080", false, true},
		{"ipv6 default port", "[::1]:80", "http://[::1]", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+tc.host+"/api/x", nil)
			req.Host = tc.host
			req.Header.Set("Origin", tc.origin)
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			if got := sameOrigin(req); got != tc.want {
				t.Fatalf("sameOrigin(%q, %q, tls=%v) = %v, want %v", tc.host, tc.origin, tc.tls, got, tc.want)
			}
		})
	}
}
