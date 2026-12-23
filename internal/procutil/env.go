package procutil

import (
	"runtime"
	"slices"
	"strings"
)

// WithoutEnv is env, a list of "KEY=value" entries, without the variables
// named. Windows compares variable names without regard to case. env itself is
// left as it was.
func WithoutEnv(env, names []string) []string {
	if len(names) == 0 {
		return env
	}
	same := func(a, b string) bool { return a == b }
	if runtime.GOOS == "windows" {
		same = strings.EqualFold
	}
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.ContainsFunc(names, func(hidden string) bool { return same(name, hidden) }) {
			kept = append(kept, entry)
		}
	}
	return kept
}
