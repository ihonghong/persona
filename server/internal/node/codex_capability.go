package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexCapability is the closed capability level set; the canonical value type
// and mode classification live in the node-free codex leaf.
type codexCapability = codex.Capability

var (
	codexCapReadOnly  = codex.CapabilityReadOnly
	codexCapWorkspace = codex.CapabilityWorkspace
	codexCapFull      = codex.CapabilityFull
)

const (
	codexReadOnlyNetworkProfile = codex.ReadOnlyNetworkProfile
	codexReadOnlySandboxConfig  = codex.ReadOnlySandboxConfig
	codexReadOnlyDefaultPermCfg = codex.ReadOnlyDefaultPermCfg
	codexReadOnlyExtendsCfg     = codex.ReadOnlyExtendsCfg
	codexReadOnlyNetworkCfg     = codex.ReadOnlyNetworkCfg
)

type codexCapabilitySpec struct {
	approval      string
	threadSandbox string
	turnType      string
	networkAccess bool
	writableRoots bool
}

var codexCapabilityTable = map[codexCapability]codexCapabilitySpec{
	codexCapReadOnly: {
		approval:      "never",
		threadSandbox: "read-only",
		turnType:      "readOnly",
		networkAccess: true,
	},
	codexCapWorkspace: {
		approval:      "on-request",
		threadSandbox: "workspace-write",
		turnType:      "workspaceWrite",
		networkAccess: false,
		writableRoots: true,
	},
	codexCapFull: {
		approval:      "never",
		threadSandbox: "danger-full-access",
		turnType:      "dangerFullAccess",
	},
}

// codexLegacyWorkspaceSpec preserves the existing untrusted/network-open
// workspace-write semantics for legacy "default" and "acceptEdits" modes while
// unified capability levels route through codexCapabilityTable.
var codexLegacyWorkspaceSpec = codexCapabilitySpec{
	approval:      "untrusted",
	threadSandbox: "workspace-write",
	turnType:      "workspaceWrite",
	networkAccess: true,
	writableRoots: true,
}

func codexCapabilitySpecFor(level codexCapability) codexCapabilitySpec {
	if spec, ok := codexCapabilityTable[level]; ok {
		return spec
	}
	return codexCapabilityTable[codexCapReadOnly]
}

// codexCapabilityOfMode classifies a unified capability level or legacy
// permission_mode string into its Codex capability level.
func codexCapabilityOfMode(mode string) (codexCapability, bool) {
	return codex.CapabilityOfMode(mode)
}

// codexModeIsReadOnly reports whether mode maps to the Codex readonly capability.
func codexModeIsReadOnly(mode string) bool {
	return codex.ModeIsReadOnly(mode)
}

// codexPolicySpec resolves a unified capability level or legacy permission mode
// to its Codex thread/turn sandbox and approval specification.
func codexPolicySpec(mode string) codexCapabilitySpec {
	switch mode {
	case codexCapReadOnly.Name(), "read-only", proto.ModePlan:
		return codexCapabilitySpecFor(codexCapReadOnly)
	case codexCapWorkspace.Name(), "auto":
		return codexCapabilitySpecFor(codexCapWorkspace)
	case codexCapFull.Name(), proto.ModeBypass:
		return codexCapabilitySpecFor(codexCapFull)
	default:
		return codexLegacyWorkspaceSpec
	}
}

// sandboxPolicy builds the Codex app-server turn/start sandboxPolicy payload.
// Read-only turns never carry writableRoots, even if memDir is provided.
func (s codexCapabilitySpec) sandboxPolicy(memDir string) map[string]any {
	switch s.turnType {
	case "readOnly":
		return map[string]any{"type": "readOnly", "networkAccess": s.networkAccess}
	case "dangerFullAccess":
		return map[string]any{"type": "dangerFullAccess"}
	default:
		roots := []string{}
		if s.writableRoots && memDir != "" {
			roots = append(roots, memDir)
		}
		return map[string]any{
			"type":                "workspaceWrite",
			"writableRoots":       roots,
			"networkAccess":       s.networkAccess,
			"excludeTmpdirEnvVar": false,
			"excludeSlashTmp":     false,
		}
	}
}

// cliReadOnlyArgs returns the Codex CLI flags enforcing the mapped sandbox and
// approval policy on terminal launches. For networked read-only turns, passing
// `-c sandbox_mode="read-only"` with the `:read-only` permissions profile and
// `network.enabled=true` (instead of `--sandbox read-only`, which overrides
// `default_permissions` and disables network access) enforces kernel-denied
// disk writes with loopback reporting and HTTPS reads from turn 1.
func (s codexCapabilitySpec) cliReadOnlyArgs() []string {
	if s.turnType == "readOnly" && s.networkAccess {
		return []string{
			"-c", codexReadOnlySandboxConfig,
			"-c", codexReadOnlyDefaultPermCfg,
			"-c", codexReadOnlyExtendsCfg,
			"-c", codexReadOnlyNetworkCfg,
			"--ask-for-approval", s.approval,
		}
	}
	return []string{"--sandbox", s.threadSandbox, "--ask-for-approval", s.approval}
}

const codexReadOnlyNetworkConfigAllBits = codex.ReadOnlyNetworkConfigAllBits

// codexReadOnlyNetworkConfigBit identifies one of the exact `-c` overrides
// emitted by cliReadOnlyArgs for networked read-only starts.
func codexReadOnlyNetworkConfigBit(raw string) uint8 {
	return codex.ReadOnlyNetworkConfigBit(raw)
}

// codexHasReadOnlyNetworkArgs recognizes the complete CLI profile while allowing
// independent model/effort overrides. Permission selectors or conflicting
// permission overrides cannot be mistaken for that profile.
func codexHasReadOnlyNetworkArgs(argv []string) bool {
	return codex.HasReadOnlyNetworkArgs(argv, codexValueFlags)
}

// codexStartHasReadOnlyNetworkConfig reports whether thread/start params carry
// Persona's networked read-only permissions profile in params["config"].
func codexStartHasReadOnlyNetworkConfig(params map[string]any) bool {
	cfg, _ := params["config"].(map[string]any)
	if cfg == nil {
		return false
	}
	mode, _ := cfg["sandbox_mode"].(string)
	defPerm, _ := cfg["default_permissions"].(string)
	return mode == "read-only" && defPerm == codexReadOnlyNetworkProfile
}
