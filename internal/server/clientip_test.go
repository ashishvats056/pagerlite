package server

import (
	"net/http/httptest"
	"testing"
)

func TestClientIP(t *testing.T) {
	s := &Server{}
	req := func(remote, xff string) string {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return s.clientIP(r)
	}
	if got := req("203.0.113.5:4000", "1.2.3.4"); got != "203.0.113.5" {
		t.Errorf("header ignored when not configured: %s", got)
	}
	s.ipHeader = "X-Forwarded-For"
	cases := map[[2]string]string{
		{"10.0.0.1:1", "6.6.6.6, 198.51.100.7"}: "198.51.100.7", // last hop, set by our proxy
		{"10.0.0.1:1", "not-an-ip"}:             "10.0.0.1",     // junk falls back to the peer
		{"10.0.0.1:1", ""}:                      "10.0.0.1",
		{"[2001:db8:1:2:aaaa::1]:443", ""}:      "2001:db8:1:2::/64", // IPv6 keyed by /64
		{"garbage", ""}:                         "unknown",
	}
	for in, want := range cases {
		if got := req(in[0], in[1]); got != want {
			t.Errorf("%v: got %s want %s", in, got, want)
		}
	}
}

func TestLimiterHardCap(t *testing.T) {
	l := newLimiter(1, 1)
	for i := 0; i < maxBuckets+5; i++ {
		l.allow(string(rune(i)) + "k")
	}
	if len(l.buckets) > maxBuckets {
		t.Fatalf("limiter grew past its cap: %d", len(l.buckets))
	}
}
