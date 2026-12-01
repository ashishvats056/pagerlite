// Package model holds the small set of types shared by every other package.
//
// Lifecycle of an incident:
//
//	            trigger (new dedup key)
//	                    │
//	                    ▼
//	┌──────────── triggered ────────────┐
//	│ ack (link, call, reply, API)      │ resolve (source, link, API)
//	▼                                   ▼
//	acknowledged ──── resolve ────► resolved
//
// A trigger for a key that is already open only bumps the event count.
// A resolve for a key with no open incident is ignored.
package model

import (
	"fmt"
	"strings"
	"time"
)

// Severity is the normalised urgency of an event.
type Severity string

const (
	SeverityCritical Severity = "critical"
	SeverityError    Severity = "error"
	SeverityWarning  Severity = "warning"
	SeverityInfo     Severity = "info"
)

// ParseSeverity maps common spellings onto the four levels.
// Unknown or empty values become error, so an unrecognised alert still pages.
func ParseSeverity(s string) Severity {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical", "crit", "p1", "sev1", "fatal", "emergency", "alert", "high":
		return SeverityCritical
	case "warning", "warn", "p3", "sev3", "low", "medium":
		return SeverityWarning
	case "info", "informational", "p4", "p5", "sev4", "ok", "notice", "debug":
		return SeverityInfo
	default:
		return SeverityError
	}
}

// Action says whether an event opens or closes an incident.
type Action string

const (
	ActionTrigger Action = "trigger"
	ActionResolve Action = "resolve"
)

// Event is what every source integration is normalised into.
type Event struct {
	Integration string            // config name of the integration that received it
	Source      string            // integration type, e.g. "alertmanager"
	DedupKey    string            // same key = same incident while it is open
	Action      Action            // trigger or resolve
	Title       string            // short, shown in SMS / call
	Summary     string            // longer detail, shown where space allows
	Severity    Severity          // normalised severity
	Labels      map[string]string // free-form, used by routing rules
	Links       []string          // dashboard / runbook links
}

// Validate checks the fields every event must have.
func (e Event) Validate() error {
	if e.DedupKey == "" {
		return fmt.Errorf("event has no dedup key")
	}
	if e.Action != ActionTrigger && e.Action != ActionResolve {
		return fmt.Errorf("event action %q is not trigger or resolve", e.Action)
	}
	if e.Action == ActionTrigger && e.Title == "" {
		return fmt.Errorf("trigger event has no title")
	}
	return nil
}

// Status of an incident.
type Status string

const (
	StatusTriggered    Status = "triggered"
	StatusAcknowledged Status = "acknowledged"
	StatusResolved     Status = "resolved"
)

// Incident is the persisted, routed form of a triggering event.
type Incident struct {
	ID             int64
	Integration    string
	DedupKey       string
	Status         Status
	Title          string
	Summary        string
	Severity       Severity
	Labels         map[string]string
	Links          []string
	Policy         string    // escalation policy name chosen by routing
	Level          int       // current escalation level index
	Loop           int       // how many times the policy has been repeated
	LevelStartedAt time.Time // when the current level began
	EventCount     int
	CreatedAt      time.Time
	UpdatedAt      time.Time
	AckedBy        string
	AckedAt        *time.Time
	ResolvedBy     string
	ResolvedAt     *time.Time
}

// Open reports whether the incident still needs attention or tracking.
func (i Incident) Open() bool { return i.Status != StatusResolved }
