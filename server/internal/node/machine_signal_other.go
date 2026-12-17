//go:build !linux && !darwin

package node

import machinelocal "github.com/nwverse/persona/server/internal/machineops/local"

// osSendProcessSignal delegates to the standalone local process helper, which reports the
// unsupported platform.
func osSendProcessSignal(pid int, sig string) error {
	return machinelocal.SendProcessSignal(pid, sig)
}
