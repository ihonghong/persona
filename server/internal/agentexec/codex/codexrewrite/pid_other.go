//go:build !linux

package codexrewrite

// OpenThreadIDs returns (nil, false) on non-Linux platforms; callers fall back
// to cross-platform open rollout inspection.
func OpenThreadIDs([]int, string) (map[string]bool, bool) {
	return nil, false
}
