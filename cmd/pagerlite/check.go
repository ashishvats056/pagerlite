package main

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"pagerlite/internal/config"
	"pagerlite/internal/notify"
)

// check validates the config the same way serve does, then prints what an
// org (or a setup agent) needs next: webhook URLs and warnings.
func check(path string, out io.Writer) error {
	log := newLogger()
	cfg, notifiers, err := load(path, log) // also builds every integration parser
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "config OK")
	fmt.Fprintln(out, "\nWebhook URLs (paste into each monitoring tool; keep them secret):")
	for _, in := range cfg.Integrations {
		fmt.Fprintf(out, "  %-18s %-13s %s/hooks/%s/%s\n", in.Name, in.Type, cfg.Server.PublicURL, in.Name, mask(in.Tokens[0]))
	}
	for _, hb := range cfg.Heartbeats {
		fmt.Fprintf(out, "  %-18s %-13s %s/hooks/%s/%s  (ping at least every %s)\n", hb.Name, "heartbeat",
			cfg.Server.PublicURL, hb.Name, mask(hb.Tokens[0]), hb.Interval.Duration)
	}
	var inbound []string
	for name, n := range notifiers {
		if _, ok := n.(notify.Inbound); ok {
			inbound = append(inbound, fmt.Sprintf("  %-18s %s/cb/%s", name, cfg.Server.PublicURL, name))
		}
	}
	if len(inbound) > 0 {
		sort.Strings(inbound)
		fmt.Fprintln(out, "\nProvider callback URLs (for replies and keypresses):")
		fmt.Fprintln(out, strings.Join(inbound, "\n"))
	}
	warnings := warnings(cfg, notifiers)
	if len(warnings) > 0 {
		fmt.Fprintln(out, "\nWarnings:")
		for _, w := range warnings {
			fmt.Fprintln(out, "  - "+w)
		}
	}
	return nil
}

// mask shows enough of a token to recognise it without printing it whole.
func mask(t string) string {
	if len(t) <= 8 {
		return "****"
	}
	return t[:4] + "…" + t[len(t)-4:] + "  (full token is in your config)"
}

func warnings(cfg *config.Config, notifiers map[string]notify.Notifier) []string {
	var out []string
	if cfg.Server.WatchdogURL == "" {
		out = append(out, "server.watchdog_url is not set: if this pager dies, nobody will know. "+
			"Point it at a free dead-man's switch such as healthchecks.io.")
	}
	for name, pol := range cfg.Policies {
		if !hasCall(pol, notifiers) {
			out = append(out, fmt.Sprintf("policy %q has no voice call step; messages alone rarely wake people at night", name))
		}
		for li, l := range pol.Levels {
			for _, raw := range l.Notify {
				step, _ := config.ParseStep(raw)
				out = append(out, missingContacts(cfg, name, li, l.Targets, step.Channel)...)
			}
		}
	}
	for name, ch := range cfg.Channels {
		if !strings.HasSuffix(ch.Type, "_sms") {
			continue
		}
		if _, ok := ch.Settings["body_template"]; ok {
			continue
		}
		for _, u := range cfg.Users {
			if strings.HasPrefix(strings.ReplaceAll(u.Contacts[ch.To], " ", ""), "+91") {
				out = append(out, fmt.Sprintf("channel %q sends SMS to Indian numbers without body_template; "+
					"Indian carriers drop SMS that do not match a DLT-registered template", name))
				break
			}
		}
	}
	out = append(out, noteWarnings(cfg)...)
	sort.Strings(out)
	return out
}

func hasCall(pol config.Policy, notifiers map[string]notify.Notifier) bool {
	for _, l := range pol.Levels {
		for _, raw := range l.Notify {
			step, _ := config.ParseStep(raw)
			if n, ok := notifiers[step.Channel]; ok && notify.IsCall(n) {
				return true
			}
		}
	}
	return false
}

func missingContacts(cfg *config.Config, policy string, level int, targets []string, channel string) []string {
	to := cfg.Channels[channel].To
	if to == "" {
		return nil
	}
	var out []string
	for _, t := range targets {
		var ids []string
		if id, ok := strings.CutPrefix(t, "user:"); ok {
			ids = []string{id}
		} else if s, ok := cfg.Schedules[strings.TrimPrefix(t, "schedule:")]; ok {
			ids = s.Members
		}
		for _, id := range ids {
			if u, ok := cfg.UserByID(id); ok && u.Contacts[to] == "" {
				out = append(out, fmt.Sprintf("policy %q level %d: user %q has no %q contact for channel %q",
					policy, level+1, id, to, channel))
			}
		}
	}
	return out
}
