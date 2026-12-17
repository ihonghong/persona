package assistantwire

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type connectingDiscoveryKey struct{}

// WithConnectingDiscovery marks a node that can discover tools during its handshake but is not yet
// a target for a policy invalidation.
func WithConnectingDiscovery(ctx context.Context) context.Context {
	return context.WithValue(ctx, connectingDiscoveryKey{}, true)
}

func IsConnectingDiscovery(ctx context.Context) bool {
	connecting, _ := ctx.Value(connectingDiscoveryKey{}).(bool)
	return connecting
}

const (
	NodeMCPTools                = "mcp.tools"
	NodeMCPVisibilityInvalidate = "mcp.visibility.invalidate"
	ToolVisibilityRoute         = "/api/v1/assistant/tool-visibility"
	MCPWorkSearchTool           = "work_tools_search"
	// ToolSetDesktop narrows MCP tool discovery to the Antigravity Desktop allowlist.
	ToolSetDesktop = "desktop"
)

func init() {
	Routes = append(Routes, "GET "+ToolVisibilityRoute, "PUT "+ToolVisibilityRoute)
}

type ToolVisibilityRole string

const (
	ToolRoleMain       ToolVisibilityRole = "main"
	ToolRoleLeader     ToolVisibilityRole = "leader"
	ToolRoleBackground ToolVisibilityRole = "background"
	ToolRoleOrdinary   ToolVisibilityRole = "ordinary"
)

func (r ToolVisibilityRole) Valid() bool {
	switch r {
	case ToolRoleMain, ToolRoleLeader, ToolRoleBackground, ToolRoleOrdinary:
		return true
	default:
		return false
	}
}

// ToolVisibilityRule restricts a role or session until ExpiresAt. A nil Allowlist leaves all tools eligible.
// An explicit empty Allowlist allows none.
type ToolVisibilityRule struct {
	Allowlist []string  `json:"allowlist,omitzero"`
	Denylist  []string  `json:"denylist,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

type SessionToolVisibility struct {
	wireids.AgentRef
	ToolVisibilityRule
}

// ToolVisibilityPolicies is the owner's settings document. It is never part of the extension hello.
type ToolVisibilityPolicies struct {
	Roles    map[ToolVisibilityRole]ToolVisibilityRule `json:"roles,omitempty"`
	Sessions []SessionToolVisibility                   `json:"sessions,omitempty"`
}

type ToolVisibilityMode string

const (
	ToolVisibilityOpen         ToolVisibilityMode = "open"
	ToolVisibilityCheck        ToolVisibilityMode = "check"
	ToolVisibilityUnattributed ToolVisibilityMode = "unattributed"
	ToolVisibilityFailClosed   ToolVisibilityMode = "fail_closed"
)

// ToolVisibilityDecision carries the effective filters for one discovery. A node can reuse Open until invalidated.
// Check and FailClosed are refreshed on the next local call to handle changes of role, expiry and store recovery.
type ToolVisibilityDecision struct {
	Mode      ToolVisibilityMode `json:"mode"`
	Allowlist []string           `json:"allowlist,omitzero"`
	Denylist  []string           `json:"denylist,omitempty"`
}

// Allows reports whether the decision admits the canonical tool name.
func (d ToolVisibilityDecision) Allows(name string) bool {
	switch d.Mode {
	case ToolVisibilityOpen:
		return true
	case ToolVisibilityCheck:
		return !slices.Contains(d.Denylist, name) && (d.Allowlist == nil || slices.Contains(d.Allowlist, name))
	default:
		return false
	}
}

// AllowsAdapter requires permission for the underlying operation and honors an explicit denial of its adapter.
func (d ToolVisibilityDecision) AllowsAdapter(name, authority string) bool {
	return d.Allows(authority) && !slices.Contains(d.Denylist, name)
}

func (d ToolVisibilityDecision) Filter(tools []proto.Tool, canonicalName func(string) string) []proto.Tool {
	if d.Mode == ToolVisibilityOpen || d.Mode == ToolVisibilityUnattributed {
		return tools
	}
	if d.Mode != ToolVisibilityCheck {
		return []proto.Tool{}
	}
	visible := make([]proto.Tool, 0, len(tools))
	for _, tool := range tools {
		if d.Allows(canonicalName(tool.Name)) {
			visible = append(visible, tool)
		}
	}
	return visible
}

// MCPToolsQuery is a node's discovery request. WithVisibility opts into decision metadata used only by that node.
// VisibilityOnly skips catalog work on an attributed local call whose decision needs to be checked.
type MCPToolsQuery struct {
	CatalogOnly bool `json:"catalog_only,omitempty"` // Request just the visible catalog digest and discovery metadata.
	// These caller fields are explicit on the wire, including for an unattributed non-assistant caller.
	SessionID       wireids.SessionID `json:"session_id"`
	Assistant       bool              `json:"assistant"`
	Guest           bool              `json:"guest"`
	CallerCwd       string            `json:"caller_cwd,omitempty"`
	Revision        string            `json:"revision,omitempty"`
	ToolSet         string            `json:"tool_set,omitempty"`
	LeaderOnly      bool              `json:"leader_only,omitempty"`
	WithSOTASurface bool              `json:"with_sota_surface,omitempty"`
	// WithSOTASurfaceScene opts into scene-aware selection and the expanded compact dispatch schema.
	WithSOTASurfaceScene bool              `json:"with_sota_surface_scene,omitempty"`
	SOTAClient           *SOTAClientBudget `json:"sota_client,omitempty"`
	WithVisibility       bool              `json:"with_visibility,omitempty"`
	VisibilityOnly       bool              `json:"visibility_only,omitempty"`
	// ModelSourceKnown and ModelSourceRoutine are the node's attestation of its own start/session metadata.
	// New nodes overwrite both from local state before sending; neither a runtime nor a model tool argument supplies them.
	ModelSourceKnown   bool   `json:"model_source_known,omitempty"`
	ModelSourceRoutine string `json:"model_source_routine,omitempty"`
}

type MCPToolsReply struct {
	ReadHints     []string     `json:"read_hints,omitempty"`
	CatalogDigest string       `json:"catalog_digest,omitempty"`
	Tools         []proto.Tool `json:"tools,omitzero"`
	Revision      string       `json:"revision,omitempty"`
	Unchanged     bool         `json:"unchanged,omitempty"`
	OpIDDedup     bool         `json:"op_id_dedup,omitempty"`
	// ToolLanguage identifies the owner locale used to localize a full catalog reply.
	ToolLanguage string `json:"tool_language,omitempty"`
	// Folding is true when the scene's loading policy engages. The MCP server advertises the eager tools plus
	// persona_tools_search and persona_tool_call when it is set.
	SOTASurface bool              `json:"sota_surface,omitempty"`
	SOTAScene   string            `json:"sota_scene,omitempty"`
	SOTALoading []SOTALoadingHint `json:"sota_loading,omitempty"`
	Folding     bool              `json:"folding,omitempty"`
	// SOTABudgets carries the manager's saved compact-surface byte budgets; absent keeps the shipped defaults.
	SOTABudgets    *SOTAToolBudgets        `json:"sota_budgets,omitempty"`
	Error          MCPDiscoveryFailure     `json:"error,omitempty"`
	ToolVisibility *ToolVisibilityDecision `json:"tool_visibility,omitempty"`
}

// SOTAToolBudgets are the configured budgets of the compact Assistant tool surface. Zero keeps today's default.
type SOTAToolBudgets struct {
	StartupBytes   int `json:"startup_bytes,omitempty"`
	DiscoveryBytes int `json:"discovery_bytes,omitempty"`
}

// SOTAClientBudget identifies the budget negotiated by one MCP connection.
type SOTAClientBudget struct {
	Client      CapabilityBudgetClient   `json:"client"`
	BudgetBytes int                      `json:"budget_bytes"`
	Advertised  *SOTAClientAdvertisement `json:"advertised,omitempty"`
}

// SOTAClientAdvertisement is the last complete list written to the MCP peer.
type SOTAClientAdvertisement struct {
	Session       wireids.SessionID `json:"session"`
	Revision      string            `json:"revision"`
	UsedBytes     int               `json:"used_bytes"`
	PromotedCount int               `json:"promoted_count"`
}

// SOTALoadingHint carries policy for an already-authorized catalog candidate.
type SOTALoadingHint struct {
	Name      string            `json:"name"`
	Requested CapabilityPinMode `json:"requested,omitempty"`
	Locked    bool              `json:"locked,omitempty"`
}

type MCPCallVia = proto.MCPCallVia

const (
	MCPCallViaFold       = proto.MCPCallViaFold
	MCPCallViaDiscovered = proto.MCPCallViaDiscovered
)

// MCPLocalToolsReply is the node.sock reply. The MCP process synthesizes Work Guide search from the listed tools.
type MCPLocalToolsReply struct {
	MCPToolsReply
	Session        wireids.SessionID `json:"session"`
	HideWorkSearch bool              `json:"hide_work_search,omitempty"`
}

type MCPDiscoveryFailure string
