package notify

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Headline is the one-line summary of a message, e.g.
// "[CRITICAL] DB down" or "[CRITICAL] 12 incidents: DB down, API 5xx, +10 more".
func (m Message) Headline() string {
	if len(m.Items) == 0 {
		return ""
	}
	prefix := ""
	switch m.Kind {
	case KindResolved:
		prefix = "[RESOLVED] "
	case KindTest:
		prefix = "[TEST] "
	default:
		prefix = "[" + strings.ToUpper(string(m.worstSeverity())) + "] "
	}
	if len(m.Items) == 1 {
		return prefix + m.Items[0].Title
	}
	titles := make([]string, 0, 3)
	for i, it := range m.Items {
		if i == 3 {
			break
		}
		titles = append(titles, it.Title)
	}
	rest := ""
	if extra := len(m.Items) - len(titles); extra > 0 {
		rest = fmt.Sprintf(", +%d more", extra)
	}
	return fmt.Sprintf("%s%d incidents: %s%s", prefix, len(m.Items), strings.Join(titles, ", "), rest)
}

// Text is the plain-text body for SMS, chat and email, cut to max runes
// (0 = no limit). The ack link is always kept whole at the end.
func (m Message) Text(max int) string {
	var b strings.Builder
	b.WriteString(m.Headline())
	if len(m.Items) == 1 && m.Items[0].Summary != "" {
		b.WriteString("\n")
		b.WriteString(m.Items[0].Summary)
	}
	tail := ""
	if m.Note != "" {
		note := m.Note
		if max > 0 {
			note = OneLine(note, max/3) // never crowd out the headline
		}
		tail = "\nNote: " + note
	}
	if m.AckURL != "" && m.Kind != KindResolved {
		tail += "\nAck/resolve: " + m.AckURL
	}
	return truncate(b.String(), max-utf8.RuneCountInString(tail), max > 0) + tail
}

// Speech is what a voice call reads out.
func (m Message) Speech() string {
	var b strings.Builder
	b.WriteString("This is an alert from your on-call pager. ")
	switch {
	case len(m.Items) == 0:
	case len(m.Items) == 1:
		fmt.Fprintf(&b, "Severity %s. %s. ", m.Items[0].Severity, m.Items[0].Title)
	default:
		fmt.Fprintf(&b, "%d open incidents. The first is: %s. ", len(m.Items), m.Items[0].Title)
	}
	if m.Note != "" {
		fmt.Fprintf(&b, "Note: %s. ", m.Note)
	}
	return b.String()
}

func (m Message) worstSeverity() string {
	order := map[string]int{"critical": 4, "error": 3, "warning": 2, "info": 1}
	worst := ""
	for _, it := range m.Items {
		if order[string(it.Severity)] > order[worst] {
			worst = string(it.Severity)
		}
	}
	if worst == "" {
		return "alert"
	}
	return worst
}

// OneLine collapses whitespace (including newlines and tabs) to single
// spaces and cuts to max runes. Use it for provider fields that reject
// newlines, such as WhatsApp template parameters.
func OneLine(s string, max int) string {
	return truncate(strings.Join(strings.Fields(s), " "), max, max > 0)
}

func truncate(s string, max int, enabled bool) string {
	if !enabled || utf8.RuneCountInString(s) <= max {
		return s
	}
	if max <= 1 {
		return ""
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}
