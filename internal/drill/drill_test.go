// Package drill is the live drill: it runs a built pagerlite binary end to end
// against mock Twilio and mock Meta WhatsApp Cloud servers, and plays the
// people being paged (answering calls, pressing digits, tapping buttons,
// texting replies) with correctly signed callbacks, plus forged ones.
//
// It takes about four minutes, because it waits on pagerlite's real timers
// (notify delays, retries, escalate_after). Run it with `make drill`, which
// builds bin/pagerlite and sets PAGERLITE_DRILL_BIN; `make test` skips it.
// On a failure the drill's directory (config, pager.log, database) is kept and
// its path printed.
package drill

import (
	"os"
	"reflect"
	"testing"
)

func TestDrill(t *testing.T) {
	bin := os.Getenv("PAGERLITE_DRILL_BIN")
	if bin == "" {
		t.Skip("live drill: run `make drill` (or set PAGERLITE_DRILL_BIN to a pagerlite binary)")
	}
	h := newHarness(t, bin)
	scenarios := []struct {
		name string
		run  func(*testing.T, *harness)
	}{
		{"setup", setupScenario},
		{"happy", happyScenario},
		{"fallthrough", fallthroughScenario},
		{"unreachable", unreachableScenario},
		{"replies", repliesScenario},
		{"log", logScenario},
	}
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) { s.run(t, h) })
	}
}

func TestRepeatedKeys(t *testing.T) {
	tests := []struct {
		doc  string
		want []string
	}{
		{`{"time":"t","level":"INFO","msg":"m","id":1}`, nil},
		{`{"time":"t","level":"INFO","msg":"escalating","level":2}`, []string{"level"}},
		{`{"a":{"b":1,"b":2},"c":[{"d":1,"d":1}]}`, []string{"b", "d"}},
		{`{"a":{"x":1},"b":{"x":1}}`, nil},
	}
	for _, tt := range tests {
		got, err := repeatedKeys([]byte(tt.doc))
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("repeatedKeys(%s) = %v, %v; want %v", tt.doc, got, err, tt.want)
		}
	}
}

func TestAckTokens(t *testing.T) {
	got := ackTokens([]event{
		{Params: []string{"Disk full", "-", "http://x/a/tok1"}, Buttons: []string{"ack:tok1", "resolve:tok1"}},
		{Body: "Disk full. Ack: http://x/a/tok2"},
		{Body: "no link here"},
	})
	want := map[string]bool{"tok1": true, "tok2": true}
	if len(got) != len(want) || !want[got[0]] || !want[got[1]] {
		t.Errorf("ackTokens = %v, want tok1 and tok2", got)
	}
}
