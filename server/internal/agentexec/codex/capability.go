package codex

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Capability is the closed capability level mapped to Codex sandbox and
// approval settings, aligned with the unified capability table:
//   - readonly:  readOnly + networkAccess: true + approval never
//   - workspace: workspaceWrite + approval on-request
//   - full:      danger-full-access + approval never
//
// The zero value is not a valid level; classify modes through CapabilityOfMode.
type Capability struct{ name string }

// Name returns the stable level identifier ("readonly", "workspace", "full").
func (c Capability) Name() string { return c.name }

var (
	CapabilityReadOnly  = Capability{name: "readonly"}
	CapabilityWorkspace = Capability{name: "workspace"}
	CapabilityFull      = Capability{name: "full"}
)

const (
	// ReadOnlyNetworkProfile is the Persona permissions profile name used for
	// networked read-only turns.
	ReadOnlyNetworkProfile = "persona_readonly_network"
	// ReadOnlySandboxConfig is the exact -c sandbox override.
	ReadOnlySandboxConfig = `sandbox_mode="read-only"`
	// ReadOnlyDefaultPermCfg points default_permissions at the profile.
	ReadOnlyDefaultPermCfg = `default_permissions="` + ReadOnlyNetworkProfile + `"`
	// ReadOnlyExtendsCfg extends :read-only with the profile.
	ReadOnlyExtendsCfg = `permissions.` + ReadOnlyNetworkProfile + `.extends=":read-only"`
	// ReadOnlyNetworkCfg enables loopback/HTTPS reporting under the profile.
	ReadOnlyNetworkCfg = `permissions.` + ReadOnlyNetworkProfile + `.network.enabled=true`
)

// ReadOnlyNetworkConfigAllBits is the complete set of recognized -c overrides
// emitted for a networked read-only start.
const ReadOnlyNetworkConfigAllBits uint8 = 1<<0 | 1<<1 | 1<<2 | 1<<3

// ReadOnlyNetworkConfigBit identifies one of the exact -c overrides emitted by
// the networked read-only profile; 0 for anything else.
func ReadOnlyNetworkConfigBit(raw string) uint8 {
	switch raw {
	case ReadOnlySandboxConfig:
		return 1 << 0
	case ReadOnlyDefaultPermCfg:
		return 1 << 1
	case ReadOnlyExtendsCfg:
		return 1 << 2
	case ReadOnlyNetworkCfg:
		return 1 << 3
	default:
		return 0
	}
}

// CapabilityOfMode classifies a unified capability level or legacy
// permission_mode string into its Codex capability level.
func CapabilityOfMode(mode string) (Capability, bool) {
	switch mode {
	case CapabilityReadOnly.name, "read-only", proto.ModePlan:
		return CapabilityReadOnly, true
	case CapabilityWorkspace.name, "auto", proto.ModeDefault, "acceptEdits":
		return CapabilityWorkspace, true
	case CapabilityFull.name, proto.ModeBypass:
		return CapabilityFull, true
	default:
		return Capability{}, false
	}
}

// ModeIsReadOnly reports whether mode maps to the Codex readonly capability.
func ModeIsReadOnly(mode string) bool {
	level, ok := CapabilityOfMode(mode)
	return ok && level == CapabilityReadOnly
}

// HasReadOnlyNetworkArgs recognizes the complete CLI profile while allowing
// independent model/effort overrides. Permission selectors or conflicting
// permission overrides cannot be mistaken for that profile. valueFlags names
// the options that consume the following argv element.
func HasReadOnlyNetworkArgs(argv []string, valueFlags map[string]bool) bool {
	var profile uint8
	for i := 1; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		flag, value, attached := strings.Cut(arg, "=")
		if !strings.HasPrefix(arg, "--") && len(arg) > 2 {
			flag, value, attached = arg[:2], arg[2:], true
			value = strings.TrimPrefix(value, "=")
		}
		if !attached && (valueFlags[flag] || flag == "-P" || flag == "--permissions" || flag == "--permissions-profile") {
			if i+1 >= len(argv) {
				return false
			}
			i++
			value = argv[i]
		}
		switch flag {
		case "-c", "--config":
			if bit := ReadOnlyNetworkConfigBit(value); bit != 0 {
				profile |= bit
				continue
			}
			key, _, _ := strings.Cut(value, "=")
			key = strings.Trim(key, " \t\"'")
			key = strings.ReplaceAll(strings.ReplaceAll(key, " ", ""), "\t", "")
			if key == "sandbox_mode" || key == "default_permissions" || key == "permissions" || strings.HasPrefix(key, "permissions.") {
				return false
			}
		case "-s", "--sandbox", "--full-auto", "--yolo", "--dangerously-bypass-approvals-and-sandbox", "--add-dir", "--remote":
			return false
		case "-P", "--permissions", "--permissions-profile":
			if value != ReadOnlyNetworkProfile {
				return false
			}
		}
	}
	return profile == ReadOnlyNetworkConfigAllBits
}
