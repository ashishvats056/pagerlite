package ingest

import (
	"strings"
	"testing"
)

// With SNS raw message delivery the Notification header is still sent, but
// the body is the alarm itself.
func TestCloudWatchRawDeliveryWithHeader(t *testing.T) {
	p := mustBuild(t, "cloudwatch", nil)
	raw := `{"AlarmName":"q-depth","NewStateValue":"ALARM","Region":"EU (Ireland)"}`
	h := snsHeader("Notification")
	h.Set("X-Amz-Sns-Rawdelivery", "true")
	res, err := p.Parse([]byte(raw), h)
	if err != nil || len(res.Events) != 1 || res.Events[0].DedupKey != "q-depth" {
		t.Fatalf("raw delivery with header: %+v %v", res, err)
	}
	if res, err := p.Parse([]byte(raw), snsHeader("Notification")); err != nil || len(res.Events) != 1 {
		t.Fatalf("raw body without the rawdelivery header: %+v %v", res, err)
	}
}

func TestCleanStripsControlCharacters(t *testing.T) {
	got := clean(" a\x00b\x1bc\nd\te\x7f ", 100)
	if got != "abc\nd\te" {
		t.Fatalf("clean: %q", got)
	}
	if strings.ContainsRune(clean("\x00\x00", 10), 0) {
		t.Fatal("NUL survived")
	}
}
