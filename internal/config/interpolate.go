package config

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// refPattern matches ${NAME} and ${file:/path}. "$${" escapes a literal "${".
var refPattern = regexp.MustCompile(`\$\$\{|\$\{([^}]+)\}`)

// interpolate replaces ${...} references in every scalar value of the tree.
// It works on parsed values, not raw text, so a secret containing quotes or
// newlines can never change the YAML structure.
func interpolate(n *yaml.Node, lookup func(string) (string, bool)) error {
	missing := map[string]bool{}
	walk(n, func(s *yaml.Node) {
		s.Value = refPattern.ReplaceAllStringFunc(s.Value, func(m string) string {
			if m == "$${" {
				return "${"
			}
			ref := m[2 : len(m)-1]
			v, err := resolve(ref, lookup)
			if err != nil {
				missing[ref] = true
				return ""
			}
			return v
		})
	})
	if len(missing) == 0 {
		return nil
	}
	names := make([]string, 0, len(missing))
	for k := range missing {
		names = append(names, k)
	}
	sort.Strings(names)
	return fmt.Errorf("config references values that are not set: %s", strings.Join(names, ", "))
}

func resolve(ref string, lookup func(string) (string, bool)) (string, error) {
	if path, ok := strings.CutPrefix(ref, "file:"); ok {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	v, ok := lookup(ref)
	if !ok || v == "" {
		return "", fmt.Errorf("unset")
	}
	return v, nil
}

func walk(n *yaml.Node, fn func(*yaml.Node)) {
	if n.Kind == yaml.ScalarNode {
		fn(n)
		return
	}
	for i, c := range n.Content {
		// Interpolate mapping values only, never keys.
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			continue
		}
		walk(c, fn)
	}
}
