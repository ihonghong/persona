//go:build !darwin && !linux

package termhost

import "context"

func OrcaShellMatchesTerminal(int, string) bool { return false }
func OrcaCloseForeground(int) bool              { return false }
func OrcaCloseCwd(context.Context, int) string  { return "" }
