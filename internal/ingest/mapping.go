package ingest

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"pagerlite/internal/model"
)

// Mapping is the typed form of a preset file or an integration's
// `mapping:` block. See the spec at the top of mapper.go.
type Mapping struct {
	Items           string            `yaml:"items"`
	DedupKey        string            `yaml:"dedup_key"`
	Title           string            `yaml:"title"`
	Summary         string            `yaml:"summary"`
	Severity        string            `yaml:"severity"`
	SeverityMap     map[string]string `yaml:"severity_map"`
	DefaultSeverity string            `yaml:"default_severity"`
	Status          string            `yaml:"status"`
	ResolvedValues  []string          `yaml:"resolved_values"`
	LabelsFrom      string            `yaml:"labels_from"`
	Labels          map[string]string `yaml:"labels"`
	Links           []string          `yaml:"links"`
}

// compiledMapping is a Mapping with every expression parsed.
type compiledMapping struct {
	items, dedup, title, summary *expr
	severity, status, labelsFrom *expr
	severityMap                  map[string]model.Severity
	defaultSeverity              model.Severity // "" = use ParseSeverity("")
	resolved                     map[string]bool
	labelNames                   []string // sorted keys of labels
	labels                       map[string]*expr
	links                        []*expr
}

// mergeMapping overlays override on base per top-level key. Neither map
// is modified.
func mergeMapping(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func compileMapping(m Mapping) (compiledMapping, error) {
	var c compiledMapping
	if strings.TrimSpace(m.Title) == "" {
		return c, errors.New("mapping title is required")
	}
	if err := c.compileScalars(m); err != nil {
		return c, err
	}
	if err := c.compileSeverity(m); err != nil {
		return c, err
	}
	if err := c.compileLabels(m); err != nil {
		return c, err
	}
	for i, src := range m.Links {
		e, err := compileExpr(fmt.Sprintf("links[%d]", i), src)
		if err != nil {
			return c, err
		}
		if e != nil {
			c.links = append(c.links, e)
		}
	}
	c.resolved = make(map[string]bool, len(m.ResolvedValues))
	for _, v := range m.ResolvedValues {
		// An empty entry would turn every status-less event into a resolve.
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			c.resolved[v] = true
		}
	}
	return c, nil
}

func (c *compiledMapping) compileScalars(m Mapping) error {
	var err error
	targets := []struct {
		dst  **expr
		name string
		src  string
		path bool
	}{
		{&c.items, "items", m.Items, true},
		{&c.labelsFrom, "labels_from", m.LabelsFrom, true},
		{&c.dedup, "dedup_key", m.DedupKey, false},
		{&c.title, "title", m.Title, false},
		{&c.summary, "summary", m.Summary, false},
		{&c.severity, "severity", m.Severity, false},
		{&c.status, "status", m.Status, false},
	}
	for _, t := range targets {
		if t.path {
			*t.dst, err = compilePath(t.name, t.src)
		} else {
			*t.dst, err = compileExpr(t.name, t.src)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// levelNames are the only values severity_map and default_severity take,
// so a typo fails at startup instead of silently becoming "error".
var levelNames = map[string]model.Severity{
	"critical": model.SeverityCritical,
	"error":    model.SeverityError,
	"warning":  model.SeverityWarning,
	"info":     model.SeverityInfo,
}

func parseLevel(field, v string) (model.Severity, error) {
	s, ok := levelNames[strings.ToLower(strings.TrimSpace(v))]
	if !ok {
		return "", fmt.Errorf("mapping %s: %q is not one of critical, error, warning, info", field, v)
	}
	return s, nil
}

func (c *compiledMapping) compileSeverity(m Mapping) error {
	c.severityMap = make(map[string]model.Severity, len(m.SeverityMap))
	for k, v := range m.SeverityMap {
		s, err := parseLevel("severity_map."+k, v)
		if err != nil {
			return err
		}
		c.severityMap[k] = s
	}
	if strings.TrimSpace(m.DefaultSeverity) == "" {
		return nil
	}
	s, err := parseLevel("default_severity", m.DefaultSeverity)
	c.defaultSeverity = s
	return err
}

func (c *compiledMapping) compileLabels(m Mapping) error {
	if len(m.Labels) > maxLabels {
		return fmt.Errorf("mapping labels: at most %d labels", maxLabels)
	}
	c.labels = make(map[string]*expr, len(m.Labels))
	for name, src := range m.Labels {
		if strings.TrimSpace(name) == "" || len(name) > maxLabelKeyBytes {
			return fmt.Errorf("mapping labels: label names must be 1-%d bytes", maxLabelKeyBytes)
		}
		e, err := compileExpr("labels."+name, src)
		if err != nil {
			return err
		}
		c.labels[name] = e
		c.labelNames = append(c.labelNames, name)
	}
	sort.Strings(c.labelNames)
	return nil
}

// severityOf applies severity_map, then default_severity, then
// model.ParseSeverity.
func (c *compiledMapping) severityOf(raw string) model.Severity {
	raw = strings.TrimSpace(raw)
	if s, ok := c.severityMap[raw]; ok {
		return s
	}
	if raw == "" && c.defaultSeverity != "" {
		return c.defaultSeverity
	}
	return model.ParseSeverity(raw)
}

// actionOf matches the status value against resolved_values, ignoring case.
func (c *compiledMapping) actionOf(status string) model.Action {
	if c.resolved[strings.ToLower(strings.TrimSpace(status))] {
		return model.ActionResolve
	}
	return model.ActionTrigger
}
