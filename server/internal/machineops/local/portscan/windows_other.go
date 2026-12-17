//go:build !windows

package portscan

import "errors"

// WinProcs and WinListeners are Windows' port scan (windows.go); Linux reads /proc, macOS runs
// sysctl/ps and lsof.
func WinProcs() (map[int]Proc, error) {
	return nil, errors.New("no Windows process table here")
}

func WinListeners(map[int]string, map[string][]int, func(int) []string) ([]Listener, error) {
	return nil, errors.New("no Windows TCP table here")
}
