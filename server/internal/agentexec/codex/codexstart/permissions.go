package codexstart

import (
	"encoding/json"
	"path/filepath"
	"slices"
)

// PreservesWriteAccess verifies the app-server's sandbox reply against the
// workspace roots and explicit sandbox mode the start plan requested.
//
// roots is params["runtimeWorkspaceRoots"] (cwd first); explicitMode is the
// requested --sandbox value with its presence; readOnlyConfig says the plan
// carries Persona's networked read-only profile; sandbox is the live
// thread/start reply's sandbox JSON. sameDir resolves directory identity.
func PreservesWriteAccess(roots []string, explicitMode string, explicit bool, readOnlyConfig bool, sandbox json.RawMessage, sameDir func(string, string) bool) bool {
	mode := explicitMode
	if len(roots) == 0 && !explicit && !readOnlyConfig {
		return true
	}
	var policy struct {
		Type          string   `json:"type"`
		WritableRoots []string `json:"writableRoots"`
	}
	if err := json.Unmarshal(sandbox, &policy); err != nil {
		return false
	}
	switch policy.Type {
	case "readOnly":
		return (mode == "read-only" || readOnlyConfig) && len(roots) == 0
	case "dangerFullAccess":
		return !readOnlyConfig && (!explicit || mode == "danger-full-access")
	case "workspaceWrite":
		if readOnlyConfig || (explicit && mode != "workspace-write") {
			return false
		}
		if len(roots) == 0 {
			return true
		}
		for _, dir := range roots[1:] {
			if sameDir(dir, roots[0]) { // workspace-write always includes cwd
				continue
			}
			if !slices.ContainsFunc(policy.WritableRoots, func(root string) bool {
				return filepath.IsAbs(root) && sameDir(root, dir)
			}) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
