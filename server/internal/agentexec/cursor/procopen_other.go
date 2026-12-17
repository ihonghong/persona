//go:build !linux

package cursor

func findOpenPaths([]string, int) map[string]int { return nil }
