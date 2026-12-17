package codexhooks

import (
	"regexp"
	"slices"
	"strings"
)

// BoundaryMatcher is the built-in tool matcher the Persona write-boundary hook
// is installed for.
const BoundaryMatcher = "^(Bash|apply_patch)$"

// boundaryToolAliases are the built-in tool names a native synchronous hook can
// rewrite. Scope attestation to these aliases and leave unrelated or
// asynchronous observation hooks alone.
var boundaryToolAliases = []string{"Bash", "apply_patch", "Edit", "Write"}

// CanRewriteBoundaryTool reports whether a listed hook is a synchronous
// pre-tool hook that is trusted and may rewrite a checked command or patch.
func CanRewriteBoundaryTool(enabled, async bool, eventName, trustStatus, matcher string) bool {
	if !enabled || async || eventName != "preToolUse" || trustStatus == "untrusted" || trustStatus == "modified" {
		return false
	}
	if matcher == "" {
		return true
	}
	re, err := regexp.Compile(matcher)
	return err != nil || slices.ContainsFunc(boundaryToolAliases, re.MatchString)
}

// PatchPaths returns the write targets named by a Codex apply_patch envelope.
// Only Codex patch headers can name a write target. Diff body lines carry a
// context/add/delete prefix, and a move has a second path. An unrecognized
// envelope has no verified targets and is checked as such.
func PatchPaths(patch string) []string {
	patch = strings.TrimSpace(patch)
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return []string{}
	}
	var paths []string
	for _, line := range lines[1 : len(lines)-1] {
		if !strings.HasPrefix(line, "***") {
			continue
		}
		if line == "*** End of File" {
			continue
		}
		for _, header := range []string{"*** Add File: ", "*** Delete File: ", "*** Update File: ", "*** Move to: "} {
			if path, ok := strings.CutPrefix(line, header); ok && path != "" && strings.TrimSpace(path) == path {
				paths = append(paths, path)
				goto nextLine
			}
		}
		return []string{}
	nextLine:
	}
	if paths == nil {
		return []string{}
	}
	return paths
}
