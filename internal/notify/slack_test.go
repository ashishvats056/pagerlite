package notify

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestSlackFactoryErrors(t *testing.T) {
	wantBuildErr(t, "slack", "mention: '<!here>'", "webhook_url is required")
	wantBuildErr(t, "slack", "webhook_url: http://hooks.slack.com/services/SECRET", "webhook_url must use https")
	wantBuildErr(t, "slack", "webhook_url: https://hooks.slack.com/x\nchannel: '#ops'", "unknown key \"channel\"")
}

func TestSlackSend(t *testing.T) {
	f := newFake(t, 200, "ok")
	n := mustBuild(t, "slack", "webhook_url: "+f.URL+"/services/T0/B0/SECRET\nmention: '<!here>'")
	msg := message(1, KindAlert)
	msg.Items[0].Title = "DB <!channel> & co"
	// Team channel: the engine may send with an empty address.
	if err := n.Send(context.Background(), Recipient{}, msg); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	if r.Method != http.MethodPost || r.Path != "/services/T0/B0/SECRET" || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("request %s %s", r.Method, r.Path)
	}
	text := decodeJSON(t, r.Body)["text"].(string)
	want := "<!here> [CRITICAL] DB &lt;!channel&gt; &amp; co\nsummary DB down\nAck/resolve: " + testAckURL
	if text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
	if err := n.Send(context.Background(), recipient(), message(1, KindResolved)); err != nil {
		t.Fatal(err)
	}
	if got := decodeJSON(t, f.last(t).Body)["text"].(string); strings.Contains(got, "<!here>") {
		t.Errorf("resolved notice mentions: %q", got)
	}
}

func TestSlackErrors(t *testing.T) {
	f := newFake(t, 404, "no_service")
	n := mustBuild(t, "slack", "webhook_url: "+f.URL+"/services/T0/B0/SECRET")
	err := n.Send(context.Background(), Recipient{}, message(1, KindAlert))
	assertSafeError(t, err, "HTTP 404", "SECRET")
	if !strings.Contains(err.Error(), "no_service") {
		t.Errorf("error lacks slack code: %v", err)
	}
	err = n.Send(canceledCtx(), Recipient{}, message(1, KindAlert))
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("canceled: %v", err)
	}
}
