package main

import (
	"fmt"
	"sort"
	"strings"

	"pagerlite/internal/config"
)

// noteWarnings flags channels that may receive a fall-through page (any step
// after the first one a policy sends) but whose template leaves out the note
// saying which channel failed before.
func noteWarnings(cfg *config.Config) []string {
	var out []string
	for _, name := range fallThroughChannels(cfg) {
		ch := cfg.Channels[name]
		if why := dropsNote(ch); why != "" {
			out = append(out, fmt.Sprintf("channel %q can receive a fall-through page but %s, "+
				"so the person will not learn that the previous channel failed", name, why))
		}
	}
	return out
}

// fallThroughChannels lists channels used anywhere but the very first step
// of a policy's first level on its first pass.
func fallThroughChannels(cfg *config.Config) []string {
	seen := map[string]bool{}
	for _, pol := range cfg.Policies {
		for li, l := range pol.Levels {
			for si, raw := range l.Notify {
				step, err := config.ParseStep(raw)
				if err != nil || (li == 0 && si == 0 && pol.Repeat == 0) {
					continue
				}
				seen[step.Channel] = true
			}
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// dropsNote explains how a channel's settings leave out the note, or "".
func dropsNote(ch config.Channel) string {
	setting := func(key string) (string, bool) {
		v, ok := ch.Settings[key]
		return fmt.Sprint(v), ok
	}
	switch {
	case strings.HasSuffix(ch.Type, "_sms"):
		if t, ok := setting("body_template"); ok && !strings.Contains(t, ".Note") {
			return "its body_template does not use {{.Note}}"
		}
	case ch.Type == "http":
		if t, ok := setting("body"); ok && !strings.Contains(t, ".Note") {
			return "its body does not use {{.Note}}"
		}
	case ch.Type == "whatsapp_cloud":
		if p, ok := setting("body_params"); ok && !strings.Contains(p, "note") {
			return "its body_params do not include note"
		}
	case ch.Type == "twilio_whatsapp":
		if v, _ := setting("content_variables"); !strings.Contains(v, "note") {
			return "its content_variables do not include note"
		}
	case ch.Type == "exotel_call":
		return "exotel_call plays a fixed Exotel flow that cannot read it out"
	}
	return ""
}
