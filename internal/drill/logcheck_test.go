package drill

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// expectedWarnings are the warning and error messages the drill's scenarios
// cause on purpose (provider outages, forged callbacks, a stranger's text).
// Any other warning or error in the log fails the drill.
var expectedWarnings = map[string]bool{
	"page failed, will retry":                         true,
	"page failed, falling through":                    true,
	"every page of this level failed, escalating now": true,
	"callback rejected":                               true,
	"callback action failed":                          true,
}

var logLevels = map[string]bool{"DEBUG": true, "INFO": true, "WARN": true, "ERROR": true}

// logScenario checks pagerlite's log after the scenarios: every line is a JSON
// object with no repeated key and a real level, no unexpected warning, and no
// secret, ack token or phone number anywhere.
func logScenario(t *testing.T, h *harness) {
	raw, err := os.ReadFile(h.logPath)
	if err != nil {
		t.Fatal(err)
	}
	var bad, dups, levels, warnings []string
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for n := 1; sc.Scan(); n++ {
		line := sc.Bytes()
		var entry map[string]any // a repeated key keeps its last value, as log tools often do
		if err := json.Unmarshal(line, &entry); err != nil {
			bad = append(bad, fmt.Sprintf("line %d: %s", n, line))
			continue
		}
		if keys, _ := repeatedKeys(line); len(keys) > 0 {
			dups = append(dups, fmt.Sprintf("line %d %v: %s", n, keys, line))
		}
		level, _ := entry["level"].(string)
		msg, _ := entry["msg"].(string)
		if !logLevels[level] {
			levels = append(levels, fmt.Sprintf("line %d: %s", n, line))
		}
		if (level == "WARN" || level == "ERROR") && !expectedWarnings[msg] {
			warnings = append(warnings, fmt.Sprintf("line %d: %s", n, line))
		}
	}
	check(t, "every log line is JSON", len(bad) == 0, bad)
	check(t, "no log line repeats a key", len(dups) == 0, dups)
	check(t, "every log line has a real level", len(levels) == 0, levels)
	check(t, "no unexpected warning or error", len(warnings) == 0, warnings)

	text := string(raw)
	check(t, "no secret in the log", len(found(text, h.sec.values())) == 0, "found", len(found(text, h.sec.values())))
	tokens := ackTokens(h.mock.all())
	check(t, "no ack token in the log", len(tokens) > 0 && len(found(text, tokens)) == 0,
		len(tokens), "tokens sent,", len(found(text, tokens)), "in the log")
	check(t, "no phone number in the log", len(found(text, []string{alice, bob, stranger,
		strings.TrimPrefix(alice, "+"), strings.TrimPrefix(bob, "+")})) == 0)
}

// found lists which of needles occur in text, without repeating them.
func found(text string, needles []string) []int {
	var hits []int
	for i, n := range needles {
		if n != "" && strings.Contains(text, n) {
			hits = append(hits, i)
		}
	}
	return hits
}

var ackLinkRe = regexp.MustCompile(`/a/([A-Za-z0-9_-]+)`)

// ackTokens collects every ack token pagerlite sent to the mock providers: in
// links (WhatsApp parameters, SMS and call text) and in button payloads.
func ackTokens(events []event) []string {
	seen := map[string]bool{}
	for _, e := range events {
		for _, s := range append(append([]string{e.Body}, e.Params...), e.Buttons...) {
			for _, mm := range ackLinkRe.FindAllStringSubmatch(s, -1) {
				seen[mm[1]] = true
			}
		}
		for _, b := range e.Buttons {
			if _, tok, ok := strings.Cut(b, ":"); ok {
				seen[tok] = true
			}
		}
	}
	tokens := make([]string, 0, len(seen))
	for tok := range seen {
		tokens = append(tokens, tok)
	}
	return tokens
}

// repeatedKeys lists the keys that appear more than once in any one object of
// a JSON document. encoding/json keeps the last of a repeated key silently, so
// this walks the tokens itself.
func repeatedKeys(doc []byte) ([]string, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	var dups []string
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'):
			seen := map[string]bool{}
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				key, _ := keyTok.(string)
				if seen[key] {
					dups = append(dups, key)
				}
				seen[key] = true
				if err := walk(); err != nil {
					return err
				}
			}
			_, err = dec.Token() // the closing }
			return err
		case json.Delim('['):
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err = dec.Token() // the closing ]
			return err
		}
		return nil
	}
	return dups, walk()
}
