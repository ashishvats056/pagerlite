package main

import (
	"fmt"
	"sort"

	"pagerlite/internal/config"
)

// renamedKeys lists channel settings that were renamed, per channel type:
// old name → new name. The old names keep working for at least one minor
// release (RELEASING.md), with a warning from `pagerlite check`.
var renamedKeys = map[string]map[string]string{
	"exotel_call": {"time_limit": "max_call_length", "time_out": "ring_timeout"},
}

// renamedKeyWarnings flags channels that still use an old key name.
func renamedKeyWarnings(cfg *config.Config) []string {
	var out []string
	for name, ch := range cfg.Channels {
		renames := renamedKeys[ch.Type]
		olds := make([]string, 0, len(renames))
		for old := range renames {
			if _, ok := ch.Settings[old]; ok {
				olds = append(olds, old)
			}
		}
		sort.Strings(olds)
		for _, old := range olds {
			out = append(out, fmt.Sprintf("channel %q: %s is now called %s; the old name still works "+
				"but will be removed in a later release", name, old, renames[old]))
		}
	}
	return out
}
