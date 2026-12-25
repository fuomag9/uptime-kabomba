package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestRequestClientIPMultipleXFFHeaders(t *testing.T) {
	trusted := ParseTrustedProxies([]string{"10.0.0.0/8"})

	req, _ := http.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.5:12345"
	req.Header.Add("X-Forwarded-For", "1.2.3.4")
	req.Header.Add("X-Forwarded-For", "203.0.113.42, 10.0.0.2")

	got := requestClientIP(req, trusted)
	if got != "203.0.113.42" {
		t.Fatalf("expected 203.0.113.42, got %q", got)
	}
}

func TestClientIPCanonicalIPv6(t *testing.T) {
	trusted := ParseTrustedProxies([]string{"10.0.0.0/8"})
	got := ClientIP("10.0.0.1:443", "2001:0db8:0000:0000::0001", trusted)
	if got != "2001:db8::1" {
		t.Fatalf("expected canonical 2001:db8::1, got %q", got)
	}
}

func TestRequestClientIPIgnoresUntrustedProxy(t *testing.T) {
	trusted := ParseTrustedProxies([]string{"10.0.0.0/8"})

	req, _ := http.NewRequest("GET", "/", nil)
	req.RemoteAddr = "198.51.100.7:54321"
	req.Header.Add("X-Forwarded-For", "1.2.3.4")

	got := requestClientIP(req, trusted)
	if !strings.EqualFold(got, "198.51.100.7") {
		t.Fatalf("expected peer 198.51.100.7, got %q", got)
	}
}
