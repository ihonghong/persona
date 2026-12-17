package assistantwire

import (
	"net/url"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	CLICapabilitiesPath   = "/api/v1/assistant/cli-capabilities"
	RouteCLICapabilities  = "GET " + CLICapabilitiesPath
	DeviceCLICapabilities = "assistant.cli_capabilities"
)

const (
	CapabilityMCPServersPath    = "/api/v1/assistant/capabilities/mcp-servers"
	RouteCapabilityMCPServers   = "GET " + CapabilityMCPServersPath
	RouteSetCapabilityMCPServer = "PUT " + CapabilityMCPServersPath
	PluginsMCPServers           = "plugins.mcp_servers"
)

func init() {
	Routes = append(Routes, RouteCLICapabilities, RouteCapabilityMCPServers, RouteSetCapabilityMCPServer)
}

type MCPServerSource string

const (
	MCPServerCustom    MCPServerSource = "custom"
	MCPServerExtension MCPServerSource = "extension"
)

// ManagedMCPServer is the public view, distinct from the launch configuration that contains secrets.
type ManagedMCPServer struct {
	Name        string              `json:"name"`
	Source      MCPServerSource     `json:"source"`
	ExtensionID wireids.ExtensionID `json:"extension_id,omitempty"`
	Transport   MCPTransport        `json:"transport"`
	Command     string              `json:"command,omitempty"`
	URLHost     string              `json:"url_host,omitempty"`
	Enabled     bool                `json:"enabled"`
	PinMode     CapabilityPinMode   `json:"pin_mode"`
	PinOverride CapabilityPinMode   `json:"pin_override,omitempty"`
	EnvKeys     []string            `json:"env_keys"`
	HasSecrets  bool                `json:"has_secrets"`
}

type ManagedMCPServers struct {
	Servers             []ManagedMCPServer `json:"mcp_servers"`
	ExtensionsAvailable bool               `json:"extensions_available"`
}

// MCPServerEnablement is the requested change to a custom server's enabled state.
type MCPServerEnablement string

const (
	MCPServerEnablementUnspecified MCPServerEnablement = ""
	MCPServerEnabled               MCPServerEnablement = "enabled"
	MCPServerDisabled              MCPServerEnablement = "disabled"
)

func (e MCPServerEnablement) Valid() bool {
	switch e {
	case MCPServerEnablementUnspecified, MCPServerEnabled, MCPServerDisabled:
		return true
	default:
		return false
	}
}

// MCPServerUpdate patches a single entry. A missing field preserves the saved value, and a null env value deletes
// that key. Extension entries accept a pin choice only, addressed by their contribution name and extension ID.
type MCPServerUpdate struct {
	Name        string              `json:"name"`
	Source      MCPServerSource     `json:"source"`
	ExtensionID wireids.ExtensionID `json:"extension_id,omitempty"`
	Transport   MCPTransport        `json:"transport,omitempty"`
	Command     *string             `json:"command,omitempty"`
	Args        []string            `json:"args,omitempty"`
	URL         *string             `json:"url,omitempty"`
	Env         map[string]*string  `json:"env,omitempty"`
	Enabled     MCPServerEnablement `json:"enabled,omitempty"`
	PinMode     CapabilityPinMode   `json:"pin_mode,omitempty"`
	Delete      bool                `json:"delete,omitempty"`
}

type ExtensionMCPPin struct {
	ExtensionID wireids.ExtensionID `json:"extension_id"`
	Name        string              `json:"name"`
	Mode        CapabilityPinMode   `json:"mode"`
}

// MCPServerMount is private to Manager -> Node preparation. The node gives Env only to the stdio server.
type MCPServerMount struct {
	Name    string            `json:"name"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	URL     string            `json:"url,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

type AssistantMCPMounts struct {
	Revision      string            `json:"revision,omitempty"`
	Servers       []MCPServerMount  `json:"servers,omitempty"`
	ExtensionPins []ExtensionMCPPin `json:"extension_pins,omitempty"`
}

type CLICapabilitiesRequest struct {
	Launcher     string               `json:"launcher"`
	Cwd          string               `json:"cwd,omitempty"`
	Language     string               `json:"language,omitempty"`
	PinnedSkills PinnedSkillSelection `json:"pinned_skills,omitzero"`
}

type PinnedSkillSelection struct {
	Names          []string `json:"names,omitempty"`
	Language       string   `json:"language,omitempty"`
	LimitBytes     int      `json:"limit_bytes,omitempty"`
	ItemLimitBytes int      `json:"item_limit_bytes,omitempty"`
}

type PinnedSkillStatus string

const (
	PinnedSkillIncluded    PinnedSkillStatus = "included"
	PinnedSkillTruncated   PinnedSkillStatus = "truncated"
	PinnedSkillOverBudget  PinnedSkillStatus = "over_budget"
	PinnedSkillUnavailable PinnedSkillStatus = "unavailable"
)

type PinnedSkillSummary struct {
	Name   string            `json:"name"`
	Bytes  int               `json:"bytes"`
	Status PinnedSkillStatus `json:"status"`
}

type PinnedSkillSummaries struct {
	Bytes     int                  `json:"bytes"`
	Limit     int                  `json:"limit_bytes"`
	ItemLimit int                  `json:"item_limit_bytes"`
	Items     []PinnedSkillSummary `json:"items"`
}

type CLICapabilitiesStatus string

const (
	CLICapabilitiesReady       CLICapabilitiesStatus = "ready"
	CLICapabilitiesPartial     CLICapabilitiesStatus = "partial"
	CLICapabilitiesNoConfig    CLICapabilitiesStatus = "no_config"
	CLICapabilitiesOffline     CLICapabilitiesStatus = "offline"
	CLICapabilitiesUnavailable CLICapabilitiesStatus = "unavailable"
	CLICapabilitiesUnsupported CLICapabilitiesStatus = "unsupported"
)

type CLIConfigStatus string

const (
	CLIConfigRead       CLIConfigStatus = "read"
	CLIConfigMissing    CLIConfigStatus = "missing"
	CLIConfigInvalid    CLIConfigStatus = "invalid"
	CLIConfigUnreadable CLIConfigStatus = "unreadable"
)

type CLIConfigFile struct {
	Path   string          `json:"path"`
	Status CLIConfigStatus `json:"status"`
}

type MCPTransport string

const (
	MCPStdio MCPTransport = "stdio"
	MCPHTTP  MCPTransport = "http"
)

// LocalMCPServer is a read-only, redacted projection. It cannot carry process arguments or credential values.
type LocalMCPServer struct {
	Name       string       `json:"name"`
	Transport  MCPTransport `json:"transport"`
	Command    string       `json:"command,omitempty"`
	URLHost    string       `json:"url_host,omitempty"`
	SourcePath string       `json:"source_path"`
	EnvKeys    []string     `json:"env_keys"`
	Enabled    bool         `json:"enabled"`
}

type CLICapabilities struct {
	Launcher       string                `json:"launcher"`
	Engine         CLIEngine             `json:"engine,omitempty"`
	Status         CLICapabilitiesStatus `json:"status"`
	StatusText     string                `json:"status_text,omitempty"`
	Tools          []CLIBuiltinTool      `json:"tools"`
	Servers        []LocalMCPServer      `json:"mcp_servers"`
	Files          []CLIConfigFile       `json:"config_files"`
	SkillSummaries *PinnedSkillSummaries `json:"pinned_skill_summaries,omitempty"`
	WriteBoundary  *CLIWriteBoundary     `json:"write_boundary,omitempty"`
}

// CLIWriteBoundary reports the operator's main-chat policy. It does not attest a running process or expose paths.
type CLIWriteBoundary struct {
	Mode      proto.AssistantWriteMode `json:"mode"`
	OSSandbox bool                     `json:"os_sandbox"`
}

// MCPCommandLabel drops paths and accepts only bare executable names. In particular a shell command line,
// inline assignment, interpolation, or URL must not become part of a public configuration projection.
func MCPCommandLabel(command string) string {
	if command == "" || strings.TrimSpace(command) != command || strings.ContainsAny(command, "\x00\t\r\n\v\f") {
		return ""
	}
	normal := strings.ReplaceAll(command, `\`, "/")
	if strings.ContainsRune(normal, ' ') && (!strings.HasPrefix(normal, "/") && !strings.Contains(normal, ":/") || strings.Contains(normal, " -")) {
		return ""
	}
	name := path.Base(normal)
	if strings.Contains(command, "://") || strings.ContainsAny(command, "$=?!#&%") || name == "." || name == ".." || len(name) > 255 {
		return ""
	}
	for _, char := range name {
		if !mcpASCIIWord(char) && char != '.' && char != '-' {
			return ""
		}
	}
	return name
}

// MCPURLHost keeps the hostname from a literal HTTP URL. User info, paths, query parameters and fragments stay local.
func MCPURLHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.Hostname()
}

func MCPEnvKey(name string) bool {
	if name == "" || len(name) > 255 || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for _, char := range name {
		if !mcpASCIIWord(char) {
			return false
		}
	}
	return true
}

func mcpASCIIWord(char rune) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_'
}

// CLIEngine identifies the tool catalog a launcher uses.
type CLIEngine string

const (
	CLIClaude CLIEngine = "claude"
	CLICodex  CLIEngine = "codex"
	CLIAgy    CLIEngine = "agy"
)

// EngineForCLIName resolves the built-in launchers without starting a CLI or probing a shell profile.
func EngineForCLIName(name string) CLIEngine {
	switch name {
	case "claude":
		return CLIClaude
	case "codex":
		return CLICodex
	case "agy", "antigravity", "agy-remote-cli":
		return CLIAgy
	}
	return ""
}

type CLIToolCategory string

const (
	CLIToolExecution    CLIToolCategory = "execution"
	CLIToolFiles        CLIToolCategory = "files"
	CLIToolSearch       CLIToolCategory = "search"
	CLIToolWeb          CLIToolCategory = "web"
	CLIToolCoordination CLIToolCategory = "coordination"
)

type CLIBuiltinTool struct {
	Name        string          `json:"name"`
	Category    CLIToolCategory `json:"category"`
	Description string          `json:"description,omitempty"`
}

// DescriptionKey is the localization key for a built-in tool.
func (t CLIBuiltinTool) DescriptionKey() string {
	return "cli-capabilities.tool_" + t.descriptionName()
}

func (t CLIBuiltinTool) descriptionName() string {
	switch t.Name {
	case "Bash", "PowerShell", "exec_command", "run_command":
		return "command"
	case "Read", "read_file":
		return "read"
	case "Edit", "edit_file":
		return "edit"
	case "Write", "write_file":
		return "write"
	case "NotebookEdit", "notebook_edit":
		return "notebook"
	case "Grep", "grep_search":
		return "grep"
	case "Glob", "find_by_name":
		return "find"
	case "WebSearch", "web_search", "search_web":
		return "search_web"
	case "WebFetch", "read_url_content":
		return "fetch"
	case "Agent", "spawn_agent", "invoke_subagent":
		return "spawn_agent"
	case "AskUserQuestion", "request_user_input", "ask_question":
		return "question"
	default:
		return t.Name
	}
}

type cliToolGroup struct {
	category CLIToolCategory
	names    []string
}

// CLIBuiltins names the documented tools represented in both the local inventory and the usage report.
func CLIBuiltins(engine CLIEngine) []CLIBuiltinTool {
	var groups []cliToolGroup
	switch engine {
	case CLIClaude:
		groups = []cliToolGroup{
			{CLIToolExecution, []string{"Bash", "PowerShell"}},
			{CLIToolFiles, []string{"Read", "Edit", "Write", "NotebookEdit"}},
			{CLIToolSearch, []string{"Grep", "Glob"}},
			{CLIToolWeb, []string{"WebFetch", "WebSearch"}},
			{CLIToolCoordination, []string{"Agent", "AskUserQuestion"}},
		}
	case CLICodex:
		groups = []cliToolGroup{
			{CLIToolExecution, []string{"exec_command", "write_stdin"}},
			{CLIToolFiles, []string{"apply_patch", "view_image"}},
			{CLIToolWeb, []string{"web_search"}},
			{CLIToolCoordination, []string{"spawn_agent", "send_input", "wait_agent", "resume_agent", "close_agent", "update_plan", "request_user_input"}},
		}
	case CLIAgy:
		groups = []cliToolGroup{
			{CLIToolExecution, []string{"run_command"}},
			{CLIToolFiles, []string{"read_file", "edit_file", "write_file", "notebook_edit"}},
			{CLIToolSearch, []string{"grep_search", "find_by_name"}},
			{CLIToolWeb, []string{"search_web", "read_url_content"}},
			{CLIToolCoordination, []string{"invoke_subagent", "ask_question"}},
		}
	}
	var out []CLIBuiltinTool
	for _, group := range groups {
		for _, name := range group.names {
			out = append(out, CLIBuiltinTool{Name: name, Category: group.category})
		}
	}
	return out
}
