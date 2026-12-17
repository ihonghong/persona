package node

import (
	"github.com/nwverse/persona/server/internal/lazyre"
	machinelocal "github.com/nwverse/persona/server/internal/machineops/local"
)

// uidPattern validates the canonical UUID shape; instance tests reuse it for instance ids.
var uidPattern = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// MachineUIDPath is where the computer id lives, under dir (~/.persona). The implementation moved to
// machineops/local; this stays as the node-side delegate used by the connection kernel and nodecmd.
func MachineUIDPath(dir string) string { return machinelocal.MachineUIDPath(dir) }

// LoadMachineUID reads the computer id, creating it on first use or when the stored value is invalid.
func LoadMachineUID(dir string) (string, error) { return machinelocal.LoadMachineUID(dir) }

// ResetMachineUID writes a new computer id and returns it.
func ResetMachineUID(dir string) (string, error) { return machinelocal.ResetMachineUID(dir) }
