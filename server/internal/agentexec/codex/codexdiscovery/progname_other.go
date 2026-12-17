//go:build !windows

package codexdiscovery

import "path/filepath"

// ProgName is the program base name on Unix (the path separator is "/").
func ProgName(argv0 string) string { return filepath.Base(argv0) }
