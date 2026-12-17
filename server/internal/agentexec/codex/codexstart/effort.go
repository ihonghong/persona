package codexstart

import (
	"fmt"
	"slices"
	"strings"
)

// CheckEffort reports whether effort is one the model's catalog levels
// supports. The caller resolves the model's levels (an unknown model means the
// catalog had no opinion).
func CheckEffort(levels []string, model, effort string) error {
	if !slices.Contains(levels, effort) {
		return fmt.Errorf("Codex model %q does not support effort %q (available: %s)", model, effort, strings.Join(levels, ", "))
	}
	return nil
}
