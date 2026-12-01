package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// MinTokenLength is the shortest accepted API or integration token.
const MinTokenLength = 24

// Validate checks every cross-reference and value in the config and
// returns all problems at once, so a person (or agent) can fix them in one pass.
func (c *Config) Validate() error {
	v := &validator{}
	c.validateServer(v)
	users := c.validateUsers(v)
	c.validateChannels(v)
	c.validateSchedules(v, users)
	c.validatePolicies(v, users)
	c.validateIntegrations(v)
	c.validateRoutes(v)
	return v.err()
}

type validator struct{ problems []string }

func (v *validator) add(format string, args ...any) {
	v.problems = append(v.problems, fmt.Sprintf(format, args...))
}

func (v *validator) err() error {
	if len(v.problems) == 0 {
		return nil
	}
	return errors.New("invalid config:\n  - " + strings.Join(v.problems, "\n  - "))
}

func (c *Config) validateServer(v *validator) {
	s := c.Server
	if s.PublicURL == "" {
		v.add("server.public_url is required (the https address people and providers reach)")
	} else if u, err := url.Parse(s.PublicURL); err != nil || u.Host == "" {
		v.add("server.public_url %q is not a valid URL", s.PublicURL)
	} else if u.Scheme != "https" && !isLocalHost(u.Hostname()) {
		v.add("server.public_url must use https (http is allowed only for localhost)")
	} else if strings.Trim(u.Path, "/") != "" || u.RawQuery != "" {
		v.add("server.public_url must be just scheme and host (no path): serve pagerlite on its own host name")
	}
	if _, port, err := net.SplitHostPort(s.Listen); err != nil || port == "" {
		v.add("server.listen %q must be host:port or :port, e.g. \":8080\" or \"127.0.0.1:8080\"", s.Listen)
	}
	if s.AckTimeout != nil && s.AckTimeout.Duration < 0 {
		v.add("server.ack_timeout cannot be negative (\"0s\" turns it off)")
	}
	if len(s.APITokens) == 0 {
		v.add("server.api_tokens needs at least one token")
	}
	for i, t := range s.APITokens {
		if len(t) < MinTokenLength {
			v.add("server.api_tokens[%d] is shorter than %d characters", i, MinTokenLength)
		}
	}
	for i, r := range s.Redact {
		if _, err := regexp.Compile(r); err != nil {
			v.add("server.redact[%d] is not a valid regex: %v", i, err)
		}
	}
	if s.RetentionDays < 1 {
		v.add("server.retention_days must be at least 1")
	}
	if s.MaxPerUserPerHour < 1 {
		v.add("server.max_notifications_per_user_per_hour must be at least 1")
	}
	if s.TickInterval.Duration < 100*time.Millisecond {
		v.add("server.tick_interval must be at least 100ms")
	}
	if s.AckLinkTTL.Duration < time.Minute {
		v.add("server.ack_link_ttl must be at least 1m")
	}
	if s.BundleWindow != nil && (s.BundleWindow.Duration < 0 || s.BundleWindow.Duration > 10*time.Minute) {
		v.add("server.bundle_window must be between 0s and 10m")
	}
	if s.WatchdogURL != "" {
		if u, err := url.Parse(s.WatchdogURL); err != nil || u.Scheme != "https" || u.Host == "" {
			v.add("server.watchdog_url must be an https URL")
		}
	}
}

func (c *Config) validateUsers(v *validator) map[string]bool {
	ids := map[string]bool{}
	for i, u := range c.Users {
		switch {
		case u.ID == "":
			v.add("users[%d] has no id", i)
		case ids[u.ID]:
			v.add("user id %q is used twice", u.ID)
		}
		ids[u.ID] = true
	}
	if len(c.Users) == 0 {
		v.add("at least one user is required")
	}
	return ids
}

func (c *Config) validateChannels(v *validator) {
	if len(c.Channels) == 0 {
		v.add("at least one channel is required")
	}
	for name, ch := range c.Channels {
		if ch.Type == "" {
			v.add("channel %q has no type", name)
		}
		if ch.To != "" && !c.anyUserHas(ch.To) {
			v.add("channel %q: to: %q, but no user has a %q contact (check the spelling under users[].contacts)",
				name, ch.To, ch.To)
		}
	}
}

func (c *Config) anyUserHas(contact string) bool {
	for _, u := range c.Users {
		if u.Contacts[contact] != "" {
			return true
		}
	}
	return false
}

func (c *Config) validateSchedules(v *validator, users map[string]bool) {
	for name, s := range c.Schedules {
		loc, err := time.LoadLocation(orUTC(s.Timezone))
		if err != nil {
			v.add("schedule %q: unknown timezone %q", name, s.Timezone)
			continue
		}
		if _, err := ParseLocalTime(s.Start, loc); err != nil {
			v.add("schedule %q: start %q must look like 2026-01-05 10:00", name, s.Start)
		}
		if _, err := ParseRotation(s.Rotation); err != nil {
			v.add("schedule %q: %v", name, err)
		}
		if len(s.Members) == 0 {
			v.add("schedule %q has no members", name)
		}
		for _, m := range s.Members {
			if !users[m] {
				v.add("schedule %q: member %q is not a user", name, m)
			}
		}
		for i, o := range s.Overrides {
			if !users[o.User] {
				v.add("schedule %q override %d: %q is not a user", name, i, o.User)
			}
			from, err1 := ParseLocalTime(o.From, loc)
			to, err2 := ParseLocalTime(o.To, loc)
			if err1 != nil || err2 != nil || !to.After(from) {
				v.add("schedule %q override %d: from/to must be times like 2026-12-24 00:00 with to after from", name, i)
			}
		}
	}
}

func (c *Config) validatePolicies(v *validator, users map[string]bool) {
	if len(c.Policies) == 0 {
		v.add("at least one policy is required")
	}
	for name, p := range c.Policies {
		if len(p.Levels) == 0 {
			v.add("policy %q has no levels", name)
		}
		if p.Repeat < 0 {
			v.add("policy %q: repeat cannot be negative", name)
		}
		for li, l := range p.Levels {
			where := fmt.Sprintf("policy %q level %d", name, li+1)
			if l.EscalateAfter.Duration < minEscalateAfter {
				v.add("%s: escalate_after must be at least %s", where, minEscalateAfter)
			}
			if len(l.Targets) == 0 {
				v.add("%s has no targets", where)
			}
			for _, t := range l.Targets {
				c.checkTarget(v, where, t, users)
			}
			if len(l.Notify) == 0 {
				v.add("%s has no notify steps", where)
			}
			for _, n := range l.Notify {
				step, err := ParseStep(n)
				if err != nil {
					v.add("%s: %v", where, err)
					continue
				}
				if _, ok := c.Channels[step.Channel]; !ok {
					v.add("%s: notify step %q uses unknown channel %q", where, n, step.Channel)
				}
				if l.EscalateAfter.Duration > 0 && step.Delay >= l.EscalateAfter.Duration {
					v.add("%s: notify step %q would never run: its delay must be shorter than escalate_after (%s)",
						where, n, l.EscalateAfter.Duration)
				}
			}
		}
	}
}

func (c *Config) checkTarget(v *validator, where, t string, users map[string]bool) {
	kind, name, ok := strings.Cut(t, ":")
	switch {
	case !ok:
		v.add("%s: target %q must be schedule:<name> or user:<id>", where, t)
	case kind == "user" && !users[name]:
		v.add("%s: target %q is not a user", where, t)
	case kind == "schedule":
		if _, exists := c.Schedules[name]; !exists {
			v.add("%s: target %q is not a schedule", where, t)
		}
	case kind != "user" && kind != "schedule":
		v.add("%s: target %q must be schedule:<name> or user:<id>", where, t)
	}
}

func (c *Config) validateIntegrations(v *validator) {
	names := map[string]bool{}
	check := func(kind, name string, tokens []string) {
		switch {
		case name == "":
			v.add("%s has no name", kind)
		case !urlSafeName.MatchString(name):
			v.add("%s name %q may only contain letters, digits, - and _", kind, name)
		case names[name]:
			v.add("integration/heartbeat name %q is used twice", name)
		}
		names[name] = true
		if len(tokens) == 0 {
			v.add("%s %q needs at least one token", kind, name)
		}
		for i, t := range tokens {
			if len(t) < MinTokenLength || !urlSafeName.MatchString(t) {
				v.add("%s %q tokens[%d] must be at least %d URL-safe characters", kind, name, i, MinTokenLength)
			}
		}
	}
	for _, in := range c.Integrations {
		check("integration", in.Name, in.Tokens)
		if in.Type == "" {
			v.add("integration %q has no type", in.Name)
		}
	}
	for _, h := range c.Heartbeats {
		check("heartbeat", h.Name, h.Tokens)
		if h.Interval.Duration < time.Minute {
			v.add("heartbeat %q interval must be at least 1m", h.Name)
		}
		if !severities[h.Severity] {
			v.add("heartbeat %q severity %q must be one of critical, error, warning, info", h.Name, h.Severity)
		}
	}
}

func (c *Config) validateRoutes(v *validator) {
	if n := len(c.Routes); n == 0 || !c.Routes[n-1].Match.IsEmpty() || c.Routes[n-1].Drop {
		v.add("the last route must be a catch-all with no match and a policy " +
			"(e.g. `- policy: default`), so no alert is ever left unrouted")
	}
	sources := c.knownSources()
	for i, r := range c.Routes {
		where := fmt.Sprintf("routes[%d]", i)
		if r.Drop == (r.Policy != "") {
			v.add("%s must set exactly one of policy or drop", where)
		}
		if r.Match.IsEmpty() && i < len(c.Routes)-1 {
			v.add("%s matches everything, so the routes after it never run; move it to the end", where)
		}
		c.checkMatchValues(v, where, r.Match, sources)
		if r.Policy != "" {
			if _, ok := c.Policies[r.Policy]; !ok {
				v.add("%s uses unknown policy %q", where, r.Policy)
			}
		}
		if r.Match.TitleRegex != "" {
			if _, err := regexp.Compile(r.Match.TitleRegex); err != nil {
				v.add("%s title_regex: %v", where, err)
			}
		}
		for k, val := range r.Match.Labels {
			if re, ok := strings.CutPrefix(val, "~"); ok {
				if _, err := regexp.Compile(re); err != nil {
					v.add("%s label %q regex: %v", where, k, err)
				}
			}
		}
		if tw := r.Match.Time; tw != nil {
			if _, err := time.LoadLocation(orUTC(tw.Timezone)); err != nil {
				v.add("%s time: unknown timezone %q", where, tw.Timezone)
			}
			if _, err := ParseClock(tw.From); err != nil {
				v.add("%s time.from: %v", where, err)
			}
			if _, err := ParseClock(tw.To); err != nil {
				v.add("%s time.to: %v", where, err)
			}
			if tw.From != "" && tw.From == tw.To {
				v.add("%s time: from and to are both %q, so the window is empty", where, tw.From)
			}
			for _, d := range tw.Days {
				if _, ok := weekdays[strings.ToLower(d)]; !ok {
					v.add("%s time.days: %q is not mon..sun", where, d)
				}
			}
		}
	}
}

// minEscalateAfter keeps a typo (or a negative value) from racing through
// every level in one tick.
const minEscalateAfter = 10 * time.Second

var severities = map[string]bool{"critical": true, "error": true, "warning": true, "info": true}

// knownSources are the values an event's source can take: integration
// types (a preset name, mapped, generic, cloudwatch) and heartbeat.
func (c *Config) knownSources() map[string]bool {
	out := map[string]bool{"heartbeat": true}
	for _, in := range c.Integrations {
		out[in.Type] = true
	}
	return out
}

// checkMatchValues catches route conditions that can never match.
func (c *Config) checkMatchValues(v *validator, where string, m Match, sources map[string]bool) {
	for _, sev := range m.Severity {
		if !severities[sev] {
			v.add("%s severity %q never matches: alerts are normalised to critical, error, warning or info", where, sev)
		}
	}
	if m.Integration != "" && !c.hasSourceName(m.Integration) {
		v.add("%s integration %q is not an integration or heartbeat name", where, m.Integration)
	}
	if m.Source != "" && !sources[m.Source] {
		v.add("%s source %q is not the type of any integration (or heartbeat)", where, m.Source)
	}
}

func (c *Config) hasSourceName(name string) bool {
	for _, in := range c.Integrations {
		if in.Name == name {
			return true
		}
	}
	for _, h := range c.Heartbeats {
		if h.Name == name {
			return true
		}
	}
	return false
}

var urlSafeName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ValidTokenShape reports whether s could be a token (URL-safe, sane length).
// Used to reject junk before touching the database.
func ValidTokenShape(s string) bool {
	return len(s) >= MinTokenLength && len(s) <= 128 && urlSafeName.MatchString(s)
}

func isLocalHost(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func orUTC(tz string) string {
	if tz == "" {
		return "UTC"
	}
	return tz
}
