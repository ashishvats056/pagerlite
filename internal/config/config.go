// Package config loads and validates pager.yaml, the single file an org edits.
//
// Secrets never live in the file itself. Any string value may reference
// ${ENV_VAR} or ${file:/run/secrets/name}; a missing reference fails loading.
package config

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the whole of pager.yaml.
type Config struct {
	Server       Server              `yaml:"server"`
	Users        []User              `yaml:"users"`
	Channels     map[string]Channel  `yaml:"channels"`
	Schedules    map[string]Schedule `yaml:"schedules"`
	Policies     map[string]Policy   `yaml:"policies"`
	Integrations []Integration       `yaml:"integrations"`
	Heartbeats   []Heartbeat         `yaml:"heartbeats"`
	Routes       []Route             `yaml:"routes"`
}

// Server holds process-wide settings.
type Server struct {
	Listen        string   `yaml:"listen"`         // default ":8080"
	PublicURL     string   `yaml:"public_url"`     // https URL people and providers reach
	DataDir       string   `yaml:"data_dir"`       // default "./data"
	APITokens     []string `yaml:"api_tokens"`     // bearer tokens for /api
	RetentionDays int      `yaml:"retention_days"` // default 30
	Redact        []string `yaml:"redact"`         // extra regexes removed from titles/summaries
	// BundleWindow merges pages due to the same person within this window.
	BundleWindow *Duration `yaml:"bundle_window"` // default 30s, "0s" disables
	// MaxPerUserPerHour caps notifications sent to one person per hour.
	// Over the cap, pages wait and go out bundled; they are never dropped.
	MaxPerUserPerHour int      `yaml:"max_notifications_per_user_per_hour"` // default 60
	AckLinkTTL        Duration `yaml:"ack_link_ttl"`                        // default 72h
	// AckTimeout: an acknowledged incident whose alert fires again after
	// this long pages again as a new incident. "0s" = never.
	AckTimeout   *Duration `yaml:"ack_timeout"`   // default 4h
	TickInterval Duration  `yaml:"tick_interval"` // default 5s
	// WatchdogURL is pinged (GET) every minute so an outside dead-man's
	// switch (e.g. healthchecks.io) can alert you if the pager itself dies.
	WatchdogURL string `yaml:"watchdog_url"`
	// ClientIPHeader names the header your reverse proxy sets with the real
	// client IP (e.g. X-Forwarded-For, CF-Connecting-IP). Used for rate
	// limiting. Leave empty when not behind a proxy.
	ClientIPHeader string `yaml:"client_ip_header"`
}

// User is a person who can be paged.
type User struct {
	ID       string            `yaml:"id"`
	Name     string            `yaml:"name"`
	Contacts map[string]string `yaml:"contacts"` // e.g. phone, whatsapp, email
}

// Channel is one way of reaching people. Type picks the provider; every
// other key is provider-specific and decoded by the notify package.
type Channel struct {
	Type     string         `yaml:"type"`
	To       string         `yaml:"to"` // which contact key of the user to use
	Settings map[string]any `yaml:",inline"`
}

// Schedule is a simple rotation.
type Schedule struct {
	Timezone  string     `yaml:"timezone"` // IANA name, default UTC
	Start     string     `yaml:"start"`    // first handoff, "2026-01-05 10:00" in Timezone
	Rotation  string     `yaml:"rotation"` // daily | weekly | Go duration like 12h
	Members   []string   `yaml:"members"`  // user ids, in rotation order
	Overrides []Override `yaml:"overrides"`
}

// Override puts someone on call for a fixed window.
type Override struct {
	User string `yaml:"user"`
	From string `yaml:"from"` // "2026-12-24 00:00" in the schedule timezone
	To   string `yaml:"to"`
}

// Policy is an escalation policy.
type Policy struct {
	Repeat int     `yaml:"repeat"` // extra passes over all levels, default 0
	Levels []Level `yaml:"levels"`
}

// Level is one rung of a policy.
type Level struct {
	Targets       []string `yaml:"targets"`        // "schedule:primary", "user:alice"
	Notify        []string `yaml:"notify"`         // "whatsapp", "call@2m"
	EscalateAfter Duration `yaml:"escalate_after"` // default 10m
}

// Integration is one inbound alert source.
type Integration struct {
	Name    string         `yaml:"name"`
	Type    string         `yaml:"type"`    // preset name, "mapped", "generic", "cloudwatch"
	Tokens  []string       `yaml:"tokens"`  // several allow rotation without downtime
	Mapping map[string]any `yaml:"mapping"` // for type mapped, or to override a preset
}

// Heartbeat triggers an incident when no ping arrives within Interval.
type Heartbeat struct {
	Name     string   `yaml:"name"`
	Tokens   []string `yaml:"tokens"`
	Interval Duration `yaml:"interval"`
	Severity string   `yaml:"severity"`
}

// Route sends matching events to a policy, or drops them.
type Route struct {
	Match  Match  `yaml:"match"`
	Policy string `yaml:"policy"`
	Drop   bool   `yaml:"drop"`
}

// Match is a set of conditions that must all hold. Empty fields match anything.
type Match struct {
	Integration string            `yaml:"integration"`
	Source      string            `yaml:"source"`
	Severity    []string          `yaml:"severity"`
	Labels      map[string]string `yaml:"labels"` // exact, or "~regex"
	TitleRegex  string            `yaml:"title_regex"`
	Time        *TimeWindow       `yaml:"time"`
}

// TimeWindow matches when the current local time is inside it.
type TimeWindow struct {
	Timezone string   `yaml:"timezone"`
	Days     []string `yaml:"days"` // mon..sun, empty = every day
	From     string   `yaml:"from"` // "22:00"
	To       string   `yaml:"to"`   // "08:00", may wrap past midnight
}

// Duration is a time.Duration that reads "30s", "5m", "1h" from YAML.
type Duration struct{ time.Duration }

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("line %d: %q is not a duration like 30s or 5m", n.Line, s)
	}
	d.Duration = v
	return nil
}

// Load reads, interpolates, defaults and validates a config file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return Parse(raw, os.LookupEnv)
}

// Parse is Load without the file read; lookup resolves ${VAR} references.
func Parse(raw []byte, lookup func(string) (string, bool)) (*Config, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := interpolate(&root, lookup); err != nil {
		return nil, err
	}
	// Re-encode the resolved tree so we can decode it strictly. Line numbers
	// in errors refer to the re-encoded text, so they are mapped back to the
	// original file (see friendlyYAMLError).
	resolved, err := yaml.Marshal(&root)
	if err != nil {
		return nil, fmt.Errorf("re-encode config: %w", err)
	}
	var c Config
	if err := decodeStrict(resolved, &c); err != nil {
		var orig Config
		return nil, fmt.Errorf("config: %w", friendlyYAMLError(err, decodeStrict(raw, &orig)))
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	s := &c.Server
	if s.Listen == "" {
		s.Listen = ":8080"
	}
	if s.DataDir == "" {
		s.DataDir = "./data"
	}
	if s.RetentionDays == 0 {
		s.RetentionDays = 30
	}
	if s.MaxPerUserPerHour == 0 {
		s.MaxPerUserPerHour = 60
	}
	if s.AckLinkTTL.Duration == 0 {
		s.AckLinkTTL.Duration = 72 * time.Hour
	}
	if s.BundleWindow == nil {
		s.BundleWindow = &Duration{30 * time.Second}
	}
	if s.AckTimeout == nil {
		s.AckTimeout = &Duration{4 * time.Hour}
	}
	if s.TickInterval.Duration == 0 {
		s.TickInterval.Duration = 5 * time.Second
	}
	s.PublicURL = strings.TrimRight(s.PublicURL, "/")
	for name, p := range c.Policies {
		for i := range p.Levels {
			if p.Levels[i].EscalateAfter.Duration == 0 {
				p.Levels[i].EscalateAfter.Duration = 10 * time.Minute
			}
		}
		c.Policies[name] = p
	}
	for i := range c.Heartbeats {
		if c.Heartbeats[i].Severity == "" {
			c.Heartbeats[i].Severity = "critical"
		}
	}
}

// AckExpiry returns the ack timeout (0 = an ack never expires).
func (s Server) AckExpiry() time.Duration {
	if s.AckTimeout == nil {
		return 4 * time.Hour
	}
	return s.AckTimeout.Duration
}

// Bundle returns the bundle window (0 = bundling off).
func (s Server) Bundle() time.Duration {
	if s.BundleWindow == nil {
		return 30 * time.Second
	}
	return s.BundleWindow.Duration
}

// IsEmpty reports whether a match has no conditions (a catch-all).
func (m Match) IsEmpty() bool {
	return m.Integration == "" && m.Source == "" && len(m.Severity) == 0 &&
		len(m.Labels) == 0 && m.TitleRegex == "" && m.Time == nil
}

// UserByID finds a user.
func (c *Config) UserByID(id string) (User, bool) {
	for _, u := range c.Users {
		if u.ID == id {
			return u, true
		}
	}
	return User{}, false
}

// DecodeSettings decodes a channel's or mapping's free-form keys into dst,
// rejecting unknown keys so typos surface at startup.
func DecodeSettings(settings map[string]any, dst any) error {
	b, err := yaml.Marshal(settings)
	if err != nil {
		return err
	}
	if err := decodeStrict(b, dst); err != nil && err.Error() != "EOF" {
		return friendlyYAMLError(err, nil) // the line numbers here mean nothing to the user
	}
	return nil
}

func decodeStrict(b []byte, dst any) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	return dec.Decode(dst)
}
