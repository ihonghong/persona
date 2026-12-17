package node

import "github.com/nwverse/persona/server/internal/machineops/local/machinefile"

// logicalDriveRoots is the platform drive-root enumerator; tests substitute it. The implementation
// lives in the standalone machine-file policy package.
var logicalDriveRoots = machinefile.EnumerateLogicalDriveRoots

// machineDriveRootsFromUTF16 decodes GetLogicalDriveStringsW's NUL-separated list and normalizes each drive root.
func machineDriveRootsFromUTF16(raw []uint16) []string {
	return machinefile.DriveRootsFromUTF16(raw)
}

func normalizeDriveRoot(root string) string {
	return machinefile.NormalizeDriveRoot(root)
}
