package codextakeover

import "strings"

// HomeArgv prepends CODEX_HOME=srcHome to argv when the source home differs
// from the default home and argv does not already carry a CODEX_HOME assignment
// before the first non-assignment word.
func HomeArgv(argv []string, srcHome, defaultHome string) []string {
	if srcHome == "" || (defaultHome != "" && srcHome == defaultHome) {
		return argv
	}
	for _, w := range argv {
		if strings.HasPrefix(w, "CODEX_HOME=") {
			return argv
		}
		if !strings.Contains(w, "=") {
			break
		}
	}
	return append([]string{"CODEX_HOME=" + srcHome}, argv...)
}

// HasLeadingEnvArg reports whether argv already begins (among leading
// VAR=value words) with the given environment assignment. A flag word ends the
// leading environment block.
func HasLeadingEnvArg(argv []string, name string) bool {
	prefix := name + "="
	for _, w := range argv {
		if !strings.Contains(w, "=") || strings.HasPrefix(w, "-") {
			return false
		}
		if strings.HasPrefix(w, prefix) {
			return true
		}
	}
	return false
}
