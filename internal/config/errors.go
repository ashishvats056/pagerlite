package config

import (
	"errors"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	linePrefix   = regexp.MustCompile(`^line \d+: `)
	unknownField = regexp.MustCompile(`field (\S+) not found in type (\S+)`)
	goTypeName   = regexp.MustCompile(`\b(?:config|notify)\.[A-Za-z]+`)
)

// yamlSection names where each config struct lives, for error messages.
var yamlSection = map[string]string{
	"config.Config": "the top level", "config.Server": "server", "config.User": "users",
	"config.Schedule": "schedules", "config.Override": "a schedule override", "config.Policy": "policies",
	"config.Level": "a policy level", "config.Integration": "integrations", "config.Heartbeat": "heartbeats",
	"config.Route": "routes", "config.Match": "a route match", "config.TimeWindow": "a route time window",
}

// friendlyYAMLError rewrites a strict-decode error for people: unknown keys
// name their YAML section instead of a Go type, and line numbers are taken
// from orig (the same decode run on the original, un-interpolated file)
// when it reports the same problem, or dropped when they cannot be trusted.
func friendlyYAMLError(err, orig error) error {
	lines := splitYAMLError(err)
	origLines := map[string]string{} // message without line → message with the original line
	for _, l := range splitYAMLError(orig) {
		origLines[linePrefix.ReplaceAllString(l, "")] = l
	}
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		msg := linePrefix.ReplaceAllString(l, "")
		if withLine, ok := origLines[msg]; ok {
			msg = withLine
		}
		out = append(out, humanize(msg))
	}
	if len(out) == 1 {
		return errors.New(out[0])
	}
	return errors.New(strings.Join(out, "\n  - "))
}

func splitYAMLError(err error) []string {
	if err == nil {
		return nil
	}
	if te, ok := errors.AsType[*yaml.TypeError](err); ok {
		return te.Errors
	}
	return []string{strings.TrimPrefix(err.Error(), "yaml: ")}
}

func humanize(msg string) string {
	msg = unknownField.ReplaceAllStringFunc(msg, func(m string) string {
		parts := unknownField.FindStringSubmatch(m)
		if section, ok := yamlSection[parts[2]]; ok {
			return `unknown key "` + parts[1] + `" in ` + section
		}
		return `unknown key "` + parts[1] + `"`
	})
	return goTypeName.ReplaceAllStringFunc(msg, func(t string) string {
		if section, ok := yamlSection[t]; ok {
			return section
		}
		return "this setting"
	})
}
