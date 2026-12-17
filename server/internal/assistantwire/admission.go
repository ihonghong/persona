package assistantwire

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// The admission settings API (#26889): a read-only view of the setting with each computer's effective lines and the
// window in force now, and a write with optimistic concurrency. Both are owner routes: they carry no extension scope.
const (
	RouteAdmissionSettings      = "GET /api/v1/assistant/admission"
	RouteAdmissionSettingsWrite = "PUT /api/v1/assistant/admission"
)

func init() { Routes = append(Routes, RouteAdmissionSettings, RouteAdmissionSettingsWrite) }

// AdmissionWindow is one optional local-time override of the admission gate. A nil limit keeps the static line.
type AdmissionWindow struct {
	// Name identifies the window in diagnostics and on the approval card; optional, but unique at one level when set.
	Name string `json:"name,omitempty"`
	// Start and End are local 24-hour HH:MM times; Start after End wraps over midnight.
	Start string `json:"start"`
	End   string `json:"end"`
	// Days are ISO weekdays (1 Monday through 7 Sunday) the window starts on; empty means every day. A window that
	// wraps over midnight belongs to the day it starts on.
	Days []int `json:"days,omitempty"`
	// Timezone is the IANA zone this window is evaluated in; empty follows the computer's resolved zone.
	Timezone string `json:"timezone,omitempty"`
	// The lines this window overrides; the others keep the static value.
	MinMemoryBytes   *int64   `json:"min_memory_bytes,omitempty"`
	MaxClaudeProcs   *int     `json:"max_claude_procs,omitempty"`
	LoadPerCore      *float64 `json:"load_per_core,omitempty"`
	MaxSwapPercent   *float64 `json:"max_swap_percent,omitempty"`
	MinFreeDiskBytes *int64   `json:"min_free_disk_bytes,omitempty"`
}

// GatewayQuotaPool is an explicit operator assertion about the shared account pool behind the named launchers in a
// group. Gateway IDs and provider names must agree with usage.gateway_accounts. Nothing is inferred from the engine.
type GatewayQuotaPool struct {
	Source   string `json:"source"`
	Provider string `json:"provider"`
}

// Valid reports whether the pool names a usage source and a provider the gateways understand.
func (p GatewayQuotaPool) Valid() bool {
	return len(p.Source) <= 128 && p.Source != "" && strings.TrimSpace(p.Source) == p.Source &&
		strings.IndexFunc(p.Source, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
		}) < 0 && (p.Provider == "claude" || p.Provider == "codex" || p.Provider == "antigravity" || p.Provider == "auto")
}

// LauncherGroup is a set of launchers, by name, that share one budget, and the most tasks that may run on them at once
// across every computer (the admission setting's launcher_groups). Names are matched exactly, because a launcher's
// agent kind cannot tell a launcher that draws on the pool from a compatible one that does not. A launcher belongs to
// at most one group.
type LauncherGroup struct {
	Name      string            `json:"name"`
	Launchers []string          `json:"launchers"`
	Cap       int               `json:"cap"`
	QuotaPool *GatewayQuotaPool `json:"quota_pool,omitempty"`
}

// AdmissionSettings is the assistant.admission setting. Pointer fields leave the code default in place when nil.
// Non-positive lines are invalid except DirectionCap (where zero explicitly leaves direction concurrency unlimited)
// and MinFreeDiskBytes (where zero disables the free-disk line globally or opts one computer out of a global line).
type AdmissionSettings struct {
	// Revision is the document revision the settings API compares and writes; older settings have none.
	Revision int64 `json:"revision,omitempty"`
	// Enabled nil means on. Set it false to switch the whole gate off without redeploying.
	Enabled *bool `json:"enabled,omitempty"`
	// LoadPerCore refuses non-macOS starts when load1 exceeds cores times this (4 by default); macOS skips the hard
	// 1-minute load gate and uses load per core only as a low-priority tie-breaker (#22207).
	LoadPerCore *float64 `json:"load_per_core,omitempty"`
	// MaxSwapPercent refuses when swap usage reaches this percent (80 by default) while less than a quarter of memory
	// is available. Fixed-swap systems compare swap_used against swap_total; macOS compares swap_used against 40% of
	// physical memory (32% of RAM at the default 80) because its swapfiles grow and shrink dynamically (#18742). Values
	// outside (0, 100] keep the default; a computer reporting no swap skips the line.
	MaxSwapPercent *float64 `json:"max_swap_percent,omitempty"`
	// DirectionCap is the most running execution Agents one direction may have. Nil or zero means unlimited; only a
	// positive value imposes a limit. DirectionCapByDirection overrides it for one supervising conversation id or the
	// direction's displayed name, and DirectionCapByProject for a knowledge-base project slug; the direction map wins
	// over the project map.
	DirectionCap            *int           `json:"direction_cap,omitempty"`
	DirectionCapByDirection map[string]int `json:"direction_cap_by_direction,omitempty"`
	DirectionCapByProject   map[string]int `json:"direction_cap_by_project,omitempty"`
	// Generic machine lines. MaxClaudeProcs bounds sessions working a turn at once on one computer (the fleet's working
	// count); only a computer without a fleet snapshot falls back to its OS claude process count.
	MinMemoryBytes *int64 `json:"min_memory_bytes,omitempty"`
	MaxClaudeProcs *int   `json:"max_claude_procs,omitempty"`
	// HubMachine* override the generic lines for the hub's own computer.
	HubMinMemoryBytes *int64 `json:"hub_min_memory_bytes,omitempty"`
	HubMaxClaudeProcs *int   `json:"hub_max_claude_procs,omitempty"`
	// HubAsWorker unset or false keeps the hub's computer out of automatic placement unless no online non-hub computer
	// meets a task's hard constraints. True ranks it with every other computer; its own lines (the hub_* lines,
	// load, swap, free disk and the direction cap) still decide whether it can take a task.
	HubAsWorker proto.OptionalBool `json:"hub_as_worker,omitzero"`
	// MinFreeDiskBytes refuses a start while any writable disk the computer's latest sample reports has less free
	// space than this or when no valid writable disk reading is present; nil or 0 disables the line.
	// Machines.<id>.MinFreeDiskBytes overrides it for one computer, and 0 on a computer opts it out of a global line.
	MinFreeDiskBytes *int64 `json:"min_free_disk_bytes,omitempty"`
	// Windows are optional local-time overrides for every computer; empty (the default) keeps the static lines above
	// in force around the clock. A window only overrides the limits it names.
	Windows []AdmissionWindow `json:"windows,omitempty"`
	// Timezone is the IANA zone the windows are evaluated in when neither the window nor the computer names one;
	// empty follows the assistant's configured time zone, then the computer's own.
	Timezone string `json:"timezone,omitempty"`
	// Machines overrides any machine's lines by its id.
	Machines map[string]MachineAdmission `json:"machines,omitempty"`
	// LauncherGroups caps tasks across launchers that draw on one shared resource. Empty: no launcher line at all.
	LauncherGroups []LauncherGroup `json:"launcher_groups,omitempty"`
	// RuntimeBusyMaxWaitMinutes bounds how long a task whose start a busy runtime refused waits before its start
	// fails; nil means one hour.
	RuntimeBusyMaxWaitMinutes *int `json:"runtime_busy_max_wait_minutes,omitempty"`
	// DynamicSlots selects the headroom-slot rule: off keeps the fixed process cap, shadow computes and exposes
	// the slot estimate without refusing on it, and enforces it together with automatic process limits when on.
	// Empty means shadow.
	DynamicSlots string `json:"dynamic_slots,omitempty"`
	// Spill controls movable-task overflow: off or on_refusal (move immediately after the named machine refuses).
	// proactive is reserved for a follow-up and is rejected until its placement path is enabled. It has no effect
	// unless dynamic slots are on. Empty means off.
	Spill string `json:"spill,omitempty"`
	// RepoPaths maps a repository remote to each machine's checkout path: remote -> machine id -> absolute path.
	// It is the fallback when the source workspace's Git remote cannot be read or has no automatic mapping.
	RepoPaths map[string]map[string]string `json:"repo_paths,omitempty"`
}

// MachineAdmission is one machine's line overrides.
type MachineAdmission struct {
	MinMemoryBytes   *int64   `json:"min_memory_bytes,omitempty"`
	MaxClaudeProcs   *int     `json:"max_claude_procs,omitempty"`
	LoadPerCore      *float64 `json:"load_per_core,omitempty"`
	MaxSwapPercent   *float64 `json:"max_swap_percent,omitempty"`
	MinFreeDiskBytes *int64   `json:"min_free_disk_bytes,omitempty"`
	// DedicatedCapabilities marks this computer as dedicated to the listed capability tags (empty by default).
	// Dedicated computers are skipped by automatic placement, scheduler assignments, reroutes, health detours,
	// recommendations, and channel auto-selection unless a task requests a matching capability or explicitly
	// targets this computer (directly or via candidate_machines).
	DedicatedCapabilities []string `json:"dedicated_capabilities,omitempty"`
	// Windows are this computer's optional local-time overrides; they win over its static lines and over the
	// global windows for every line they name.
	Windows []AdmissionWindow `json:"windows,omitempty"`
	// Timezone is the IANA zone this computer's windows are evaluated in; empty follows the computer's own report.
	Timezone string `json:"timezone,omitempty"`
}

// AdmissionDefaults is the built-in line the setting falls back to, as the settings API reports it.
type AdmissionDefaults struct {
	MinMemoryBytes       int64   `json:"min_memory_bytes"`
	HubMinMemoryBytes    int64   `json:"hub_min_memory_bytes"`
	DarwinMinMemoryBytes int64   `json:"darwin_min_memory_bytes"`
	MaxClaudeProcs       int     `json:"max_claude_procs"`
	HubMaxClaudeProcs    int     `json:"hub_max_claude_procs"`
	LoadPerCore          float64 `json:"load_per_core"`
	MaxSwapPercent       float64 `json:"max_swap_percent"`
}

// AdmissionEffective is one computer's resolved lines at an instant.
type AdmissionEffective struct {
	MinMemoryBytes   int64   `json:"min_memory_bytes"`
	MaxClaudeProcs   int     `json:"max_claude_procs"`
	LoadPerCore      float64 `json:"load_per_core"`
	MaxSwapPercent   float64 `json:"max_swap_percent"`
	MinFreeDiskBytes int64   `json:"min_free_disk_bytes"`
}

// AdmissionMachineID names one computer in the settings API.
type AdmissionMachineID string

// AdmissionMachineView is one computer's row of the settings API.
type AdmissionMachineView struct {
	ID                    AdmissionMachineID `json:"id"`
	Name                  string             `json:"name,omitempty"`
	OS                    string             `json:"os,omitempty"`
	IsHub                 bool               `json:"is_hub"`
	Effective             AdmissionEffective `json:"effective"`
	DedicatedCapabilities []string           `json:"dedicated_capabilities,omitempty"`
	ActiveWindow          string             `json:"active_window,omitempty"`
	Timezone              string             `json:"timezone,omitempty"`
	TimezoneSource        string             `json:"timezone_source,omitempty"`
}

// AdmissionView is GET /api/v1/assistant/admission's answer and the write's answer after a successful save.
type AdmissionView struct {
	Revision int64                  `json:"revision"`
	Settings AdmissionSettings      `json:"settings"`
	Defaults AdmissionDefaults      `json:"defaults"`
	Machines []AdmissionMachineView `json:"machines"`
}
