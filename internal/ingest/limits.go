package ingest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	"pagerlite/internal/model"
)

// Limits applied to every event, whatever the source sends.
const (
	maxItems           = 500  // events per request
	maxTitleRunes      = 300  // title length
	maxSummaryRunes    = 2000 // summary length
	maxLabels          = 50   // label keys per event
	maxLabelKeyBytes   = 128  // longer label keys are dropped
	maxLabelValueRunes = 500  // label value length
	maxLinks           = 10   // links per event
	maxLinkBytes       = 2048 // longer links are dropped
	maxDedupKeyBytes   = 200  // longer keys are replaced by their hash
)

// decodeBody parses a request body as one JSON object or array. Numbers
// stay json.Number so IDs keep their exact digits. Errors never quote the
// body.
func decodeBody(body []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		if se, ok := errors.AsType[*json.SyntaxError](err); ok {
			return nil, fmt.Errorf("body is not valid JSON (error at byte %d)", se.Offset)
		}
		return nil, errors.New("body is not valid JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("body has data after the JSON value")
	}
	switch v.(type) {
	case map[string]any, []any:
		return v, nil
	}
	return nil, errors.New("body must be a JSON object or array")
}

// clean drops control characters other than newline and tab (a NUL would
// break env vars and logs downstream), trims s and caps it at n runes.
func clean(s string, n int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, s))
	if len(s) <= n { // fast path: byte length bounds rune count
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n]))
}

// oneLine collapses all whitespace runs (newlines included) to one space,
// so titles stay single-line in headlines, SMS and PAGER_HEADLINE.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// fingerprint is a stable key for an item that has no title and no dedup
// key: the hash of its JSON.
func fingerprint(item any) string {
	b, err := json.Marshal(item)
	if err != nil {
		return ""
	}
	return "body:" + hashKey(string(b))
}

// hashKey is the hex of the first 16 bytes of sha256(parts joined by NUL).
func hashKey(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// dedupKey picks the source's key, or falls back to a stable hash of the
// integration name and title. Over-long keys are hashed.
func dedupKey(integration, title, key string) string {
	key = strings.TrimSpace(key)
	switch {
	case key == "":
		return hashKey(integration, title)
	case len(key) > maxDedupKeyBytes:
		return hashKey(key)
	}
	return key
}

// addLabel sets labels[k] = v within the limits. It does not overwrite an
// existing key, so callers add the most important labels first.
func addLabel(labels map[string]string, k, v string) {
	k = strings.TrimSpace(k)
	v = clean(v, maxLabelValueRunes)
	if k == "" || v == "" || len(k) > maxLabelKeyBytes || len(labels) >= maxLabels {
		return
	}
	if _, ok := labels[k]; !ok {
		labels[k] = v
	}
}

// addLink appends raw if it is an absolute http(s) URL not already present.
func addLink(links []string, raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxLinkBytes || len(links) >= maxLinks {
		return links
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return links
	}
	if slices.Contains(links, raw) {
		return links
	}
	return append(links, raw)
}

// overflowKey is the dedup key of the overflow event, so repeated storms
// from one integration bump one open incident instead of opening many.
const overflowKey = "pagerlite:overflow"

// overflowEvent stands for the items of one request beyond maxItems. They
// are not processed, but a source such as Alertmanager does not retry a
// 4xx, so rejecting the whole request would page nobody at all. Instead
// the first maxItems are handled, and this event pages about the firing
// alerts left out, at their highest severity (at least error). Left-out
// resolves are not paged about: their incidents stay open until resolved.
func overflowEvent(integration, source string, total, firing int, sev model.Severity) model.Event {
	return model.Event{
		Integration: integration,
		Source:      source,
		DedupKey:    overflowKey,
		Action:      model.ActionTrigger,
		Severity:    sev,
		Title: oneLine(clean(fmt.Sprintf("%d firing alerts from %s were not processed (one request "+
			"carried %d, the limit is %d)", firing, integration, total, maxItems), maxTitleRunes)),
		Summary: fmt.Sprintf("pagerlite handled the first %d alerts of the request and left out the "+
			"rest. Check the monitoring tool for them, and send smaller groups (for Alertmanager, "+
			"group_by more labels). Resolve this incident by hand; it opens again while requests "+
			"stay too large.", maxItems),
		Labels: map[string]string{"pagerlite": "overflow"},
	}
}

// finish fills the fields every event must have so it passes Validate:
// a dedup key, and a title on trigger events (an alert without a usable
// title still pages, with a placeholder).
func finish(ev model.Event, rawKey string) model.Event {
	if ev.Action == model.ActionTrigger && ev.Title == "" {
		ev.Title = "Alert from " + ev.Integration + " (no title in payload)"
	}
	ev.DedupKey = dedupKey(ev.Integration, ev.Title, rawKey)
	if len(ev.Labels) == 0 {
		ev.Labels = map[string]string{}
	}
	return ev
}
