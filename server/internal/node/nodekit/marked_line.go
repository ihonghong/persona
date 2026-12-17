package nodekit

import "strings"

// MarkedLine is the value after marker on the last line of out that starts with it. PowerShell's WriteLine ends lines
// with CRLF, so the CR is not part of the value: kept, an unset variable would read as "\r", a relative path.
func MarkedLine(out, marker string) (string, bool) {
	value, found := "", false
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), marker); ok {
			value, found = v, true
		}
	}
	return value, found
}
