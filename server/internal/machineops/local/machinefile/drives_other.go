//go:build !windows

package machinefile

func enumerateLogicalDriveRoots() []string { return nil }
