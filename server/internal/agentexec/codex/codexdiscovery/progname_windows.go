//go:build windows

package codexdiscovery

import "strings"

// ProgName is the program name on Windows: it splits the path itself rather than
// through path/filepath so Windows paths are handled correctly, lower-cases it and
// strips .exe/.cmd/.bat (matching the node package's historical winProgName).
func ProgName(argv0 string) string {
	name := strings.TrimRight(argv0, `\/`)
	if i := strings.LastIndexAny(name, `\/:`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.ToLower(name)
	for _, ext := range [...]string{".exe", ".cmd", ".bat"} {
		if base, ok := strings.CutSuffix(name, ext); ok {
			return base
		}
	}
	return name
}
