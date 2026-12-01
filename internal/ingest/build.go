package ingest

import (
	"embed"
	"fmt"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"pagerlite/internal/config"
)

// Integration types that are not presets.
const (
	typeCloudWatch = "cloudwatch" // Go parser, see cloudwatch.go
	typeMapped     = "mapped"     // mapping written entirely in pager.yaml
)

//go:embed presets/*.yaml
var presetFS embed.FS

// presets holds each embedded preset as a raw key → value map, ready to be
// merged with an integration's overrides. File name = type name.
var presets = mustLoadPresets()

func mustLoadPresets() map[string]map[string]any {
	entries, err := presetFS.ReadDir("presets")
	if err != nil {
		panic(fmt.Sprintf("ingest: read embedded presets: %v", err))
	}
	out := make(map[string]map[string]any, len(entries))
	for _, e := range entries {
		raw, err := presetFS.ReadFile(path.Join("presets", e.Name()))
		if err != nil {
			panic(fmt.Sprintf("ingest: read preset %s: %v", e.Name(), err))
		}
		m := map[string]any{}
		if err := yaml.Unmarshal(raw, &m); err != nil {
			panic(fmt.Sprintf("ingest: parse preset %s: %v", e.Name(), err))
		}
		out[strings.TrimSuffix(e.Name(), ".yaml")] = m
	}
	return out
}

// presetNames lists every valid integration type: the presets plus
// cloudwatch and mapped, sorted.
func presetNames() []string {
	names := make([]string, 0, len(presets)+2)
	for n := range presets {
		names = append(names, n)
	}
	names = append(names, typeCloudWatch, typeMapped)
	sort.Strings(names)
	return names
}

func build(in config.Integration) (Parser, error) {
	switch in.Type {
	case typeCloudWatch:
		return newCloudWatch(in)
	case typeMapped:
		return newMapper(in, nil)
	}
	preset, ok := presets[in.Type]
	if !ok {
		return nil, fmt.Errorf("integration %q: unknown type %q (known types: %s)",
			in.Name, in.Type, strings.Join(presetNames(), ", "))
	}
	return newMapper(in, preset)
}
