//go:build !linux && !darwin

package local

import "errors"

// SendProcessSignal reports that process termination is unsupported on this platform.
func SendProcessSignal(int, string) error {
	return errors.New("process termination is supported on Linux and macOS")
}
