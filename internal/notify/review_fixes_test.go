package notify

import (
	"context"
	"net/netip"
	"strings"
	"testing"
)

func TestNetguardEmbeddedAndReserved(t *testing.T) {
	blocked := []string{
		"64:ff9b::a00:5",     // NAT64 → 10.0.0.5
		"64:ff9b::a9fe:a9fe", // NAT64 → 169.254.169.254
		"2002:a00:5::1",      // 6to4 → 10.0.0.5
		"::a00:5",            // IPv4-compatible → 10.0.0.5
		"198.18.0.1", "192.0.0.8", "240.0.0.1", "255.255.255.255",
	}
	for _, s := range blocked {
		if blockedReason(netip.MustParseAddr(s)) == "" {
			t.Errorf("%s must be blocked", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "64:ff9b::808:808", "2606:4700::1111"} {
		if why := blockedReason(netip.MustParseAddr(s)); why != "" {
			t.Errorf("%s must be allowed, got %s", s, why)
		}
	}
}

// Alert text in a URL template can't add query parameters, and an explicit
// urlquery is not applied twice.
func TestHTTPURLQueryInjection(t *testing.T) {
	f := newFake(t, 200, "")
	n := mustBuild(t, "http", "url: "+f.URL+"/send?chat_id=42&text={{.Headline}}&to={{urlquery .To}}\nallow_private_network: true")
	msg := message(1, KindAlert)
	msg.Items[0].Title = "x&chat_id=666"
	if err := n.Send(context.Background(), recipient(), msg); err != nil {
		t.Fatal(err)
	}
	q := f.last(t).Query
	if len(q["chat_id"]) != 1 || q.Get("chat_id") != "42" || !strings.Contains(q.Get("text"), "x&chat_id=666") ||
		q.Get("to") != testPhone {
		t.Fatalf("query was altered: %v", q)
	}
}

func TestEmailPort465DefaultsToImplicitTLS(t *testing.T) {
	n := mustBuild(t, "email", "host: smtp.example.com\nfrom: pager@example.com\nport: 465").(*email)
	if n.starttls {
		t.Fatal("port 465 without starttls must use implicit TLS")
	}
	wantBuildErr(t, "email", "host: smtp.example.com\nfrom: pager@example.com\nport: 465\nstarttls: true", "implicit TLS")
}
