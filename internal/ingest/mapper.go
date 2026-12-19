package ingest

// The generic field mapper. Every built-in integration except cloudwatch is
// a YAML preset (presets/<type>.yaml) run by this code; `type: mapped` runs
// it with a mapping written entirely in pager.yaml.
//
// Mapping spec
//
//	mapping:
//	  items: alerts            # optional path to an array; each element is one
//	                           # event. Empty = the whole body is one event;
//	                           # "$" = the body itself is the array.
//	  dedup_key: fingerprint   # value expression (below)
//	  title: labels.alertname  # REQUIRED
//	  summary: annotations.summary|annotations.description
//	  severity: labels.severity        # raw value, then severity_map, then
//	                                   # model.ParseSeverity
//	  severity_map: {P1: critical}     # optional exact-match map; values must
//	                                   # be critical, error, warning or info
//	  default_severity: error          # used when the severity value is empty
//	  status: status                   # raw status value
//	  resolved_values: [resolved, ok]  # case-insensitive; a match makes the
//	                                   # event a resolve, anything else triggers
//	  labels_from: labels      # optional path to an object; every string,
//	                           # number or bool value becomes a label
//	  labels: {team: labels.team}      # extra labels, each a value expression;
//	                                   # they win over labels_from
//	  links: [generatorURL, ^.externalURL]  # value expressions; empty results
//	                                        # and non-http(s) URLs are skipped
//
// Value expressions
//
//   - a.b.c        dotted path into the current item; numeric segments index
//     arrays (alerts.0.labels).
//   - ^.a.b        the same, but read from the whole request body (e.g.
//     Grafana's top-level externalURL). "$" alone is the item, "^" the body.
//   - x|y|'text'   fallbacks: the first non-empty result wins.
//   - 'text'       a literal in single quotes (no escaping; no ' inside).
//   - {{ ... }}    if the expression contains "{{" it is a Go text/template
//     run with {"item": <item>, "root": <body>}, e.g.
//     {{.item.labels.alertname}} on {{.root.receiver}}. Helpers: lower,
//     upper, default ({{default "none" .item.team}}) and get, a safe path
//     lookup ({{get .item "labels.team"}}). Walking through a missing
//     object with dots fails at run time; such a template yields "", so
//     prefer get for optional nesting. Templates are parsed once at Build.
//
// Numbers and bools are rendered as text (numbers keep their exact digits).
// An object or array is an error for title and rendered as compact JSON
// everywhere else; for links an array adds each of its elements.
//
// Merging: a preset is loaded first, then each top-level key present in the
// integration's mapping replaces the preset's key entirely (so overriding
// severity_map replaces the whole map). Unknown keys are rejected.
//
// Dedup: if dedup_key is unset or evaluates empty, the key is the hex of the
// first 16 bytes of sha256(integration name + "\x00" + title).
//
// Limits: at most 500 events per request (beyond that, the first 500 are
// handled and, if any of the rest is firing, one extra event pages about
// them, see overflowEvent); title 300 runes, summary 2000, 50 labels of at
// most 500 runes each, 10 links. Error messages name fields and paths only,
// never payload content.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

// mapper is the Parser for every preset and for type mapped.
type mapper struct {
	name   string // integration name
	source string // integration type
	m      compiledMapping
}

// newMapper merges the preset (nil for type mapped) with the
// integration's overrides and compiles the result.
func newMapper(in config.Integration, preset map[string]any) (*mapper, error) {
	var m Mapping
	if err := config.DecodeSettings(mergeMapping(preset, in.Mapping), &m); err != nil {
		return nil, fmt.Errorf("integration %q: mapping: %w", in.Name, err)
	}
	cm, err := compileMapping(m)
	if err != nil {
		return nil, fmt.Errorf("integration %q: %w", in.Name, err)
	}
	return &mapper{name: in.Name, source: in.Type, m: cm}, nil
}

// Parse implements Parser.
func (p *mapper) Parse(body []byte, _ http.Header) (Result, error) {
	root, err := decodeBody(body)
	if err != nil {
		return Result{}, err
	}
	items, err := p.items(root)
	if err != nil {
		return Result{}, err
	}
	handled, rest := items[:min(len(items), maxItems)], items[min(len(items), maxItems):]
	events := make([]model.Event, 0, len(handled)+1)
	for i, item := range handled {
		ev, err := p.event(item, root)
		if err != nil {
			return Result{}, fmt.Errorf("item %d: %w", i, err)
		}
		events = append(events, ev)
	}
	if ev, ok := p.overflow(rest, root, len(items)); ok { // never drop firing alerts silently
		events = append(events, ev)
	}
	return Result{Events: events}, nil
}

// overflow looks at the items beyond maxItems only for their status and
// severity: when any of them is firing, it returns one event that pages
// about them at their highest severity (see overflowEvent).
func (p *mapper) overflow(rest []any, root any, total int) (model.Event, bool) {
	firing, sev := 0, model.SeverityError
	for _, item := range rest {
		if p.m.actionOf(stringify(p.m.status.raw(item, root))) != model.ActionTrigger {
			continue
		}
		firing++
		if p.m.severityOf(stringify(p.m.severity.raw(item, root))) == model.SeverityCritical {
			sev = model.SeverityCritical
		}
	}
	if firing == 0 {
		return model.Event{}, false
	}
	return overflowEvent(p.name, p.source, total, firing, sev), true
}

// items returns the elements to turn into events (all of them; Parse
// applies the per-request limit).
func (p *mapper) items(root any) ([]any, error) {
	if p.m.items == nil {
		if list, isList := root.([]any); isList { // a top-level array is one event per element
			return list, nil
		}
		return []any{root}, nil
	}
	// Evaluated directly (not via raw) so an empty array is zero events
	// while a missing path is reported as a misconfiguration.
	v := p.m.items.terms[0].eval(root, root)
	if v == nil {
		return nil, fmt.Errorf("mapping items: path not found in body")
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("mapping items: value is not an array")
	}
	return list, nil
}

// event maps one item to an Event.
func (p *mapper) event(item, root any) (model.Event, error) {
	m := &p.m
	title, err := m.title.text(item, root, true)
	if err != nil {
		title = "" // not text: page with the placeholder title rather than drop the alert
	}
	ev := model.Event{
		Integration: p.name,
		Source:      p.source,
		Title:       oneLine(clean(title, maxTitleRunes)),
		Summary:     clean(stringify(m.summary.raw(item, root)), maxSummaryRunes),
		Severity:    m.severityOf(stringify(m.severity.raw(item, root))),
		Action:      m.actionOf(stringify(m.status.raw(item, root))),
		Labels:      m.labelsOf(item, root),
		Links:       m.linksOf(item, root),
	}
	key := stringify(m.dedup.raw(item, root))
	if key == "" && ev.Title == "" {
		key = fingerprint(item) // different untitled alerts must not merge
	}
	return finish(ev, key), nil
}

// labelsOf builds labels: explicit labels first (they win), then every
// scalar of labels_from in key order, within the label limits.
func (c *compiledMapping) labelsOf(item, root any) map[string]string {
	labels := map[string]string{}
	for _, name := range c.labelNames {
		addLabel(labels, name, stringify(c.labels[name].raw(item, root)))
	}
	obj, ok := c.labelsFrom.raw(item, root).(map[string]any)
	if !ok {
		return labels
	}
	for _, k := range sortedKeys(obj) {
		switch obj[k].(type) {
		case string, bool, json.Number:
			addLabel(labels, k, stringify(obj[k]))
		}
	}
	return labels
}

// linksOf evaluates every link expression; arrays add each element.
func (c *compiledMapping) linksOf(item, root any) []string {
	var links []string
	for _, e := range c.links {
		v := e.raw(item, root)
		if list, ok := v.([]any); ok {
			for _, el := range list {
				links = addLink(links, stringify(el))
			}
			continue
		}
		links = addLink(links, stringify(v))
	}
	return links
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
