package admissionline

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The admission setting's defaults, its validation and how one computer's lines resolve at an instant, kept out of the
// assistant root package (#23413, #26889). The setting's shape itself is the wire contract's (assistantwire), so the
// settings API and the root package read the same document.

// Default caps the setting falls back to.
const (
	// DefaultMaxClaudeProcs is the legacy fixed process line used while dynamic slots are off or only observed
	// in shadow mode, so enabling observation changes no admission decision.
	DefaultMaxClaudeProcs = 20
	// DefaultHubMaxClaudeProcs is the same legacy line for the hub's own computer.
	DefaultHubMaxClaudeProcs = 20
	// AutoMaxClaudeProcs removes the fixed process cap when dynamic slot enforcement is on: CPU, memory, disk
	// and swap headroom then decide how many starts fit. An explicit setting remains a hard cap.
	AutoMaxClaudeProcs = 0
	// DefaultDynamicSlots only computes and exposes the estimate. Empty settings keep this mode.
	DefaultDynamicSlots = DynamicSlotsShadow
	// DefaultSpill keeps tasks on their named machine.
	DefaultSpill = SpillOff

	// DynamicSlots values.
	DynamicSlotsOff    = "off"
	DynamicSlotsShadow = "shadow"
	DynamicSlotsOn     = "on"

	// Spill values.
	SpillOff       = "off"
	SpillOnRefusal = "on_refusal"
	SpillProactive = "proactive"

	// DefaultDirectionCap is the direction line when the setting names none: unlimited.
	DefaultDirectionCap = 0
	// DefaultRuntimeBusyWaitMinutes bounds a busy-runtime wait when the setting names none.
	DefaultRuntimeBusyWaitMinutes = 60
)

// Limits is one resolved set of machine admission lines. Its fields stay unexported so the value is built and read
// through this package, not as a bag of numbers.
type Limits struct {
	minMemory   int64
	maxProcs    int
	loadPerCore float64
	maxSwap     float64 // percent
	minFreeDisk int64   // 0 when the setting carries no free-disk line
}

// NewLimits builds a Limits value.
func NewLimits(minMemory int64, maxProcs int, loadPerCore, maxSwap float64, minFreeDisk int64) Limits {
	return Limits{minMemory: minMemory, maxProcs: maxProcs, loadPerCore: loadPerCore, maxSwap: maxSwap, minFreeDisk: minFreeDisk}
}

// MinMemory is the available-memory floor in bytes.
func (l Limits) MinMemory() int64 { return l.minMemory }

// MaxProcs is the working-session cap.
func (l Limits) MaxProcs() int { return l.maxProcs }

// LoadPerCore is the load1-per-core refusal multiplier.
func (l Limits) LoadPerCore() float64 { return l.loadPerCore }

// MaxSwap is the swap percentage that stops new Agents.
func (l Limits) MaxSwap() float64 { return l.maxSwap }

// MinFreeDisk is the free-disk floor in bytes (0: no line).
func (l Limits) MinFreeDisk() int64 { return l.minFreeDisk }

// WithWindow applies the lines w names over l; a line w leaves nil keeps the value it had.
func (l Limits) WithWindow(w *assistantwire.AdmissionWindow) Limits {
	if w == nil {
		return l
	}
	if w.MinMemoryBytes != nil && *w.MinMemoryBytes > 0 {
		l.minMemory = *w.MinMemoryBytes
	}
	if w.MaxClaudeProcs != nil && *w.MaxClaudeProcs > 0 {
		l.maxProcs = *w.MaxClaudeProcs
	}
	if w.LoadPerCore != nil && *w.LoadPerCore > 0 {
		l.loadPerCore = *w.LoadPerCore
	}
	if w.MaxSwapPercent != nil && *w.MaxSwapPercent > 0 && *w.MaxSwapPercent <= 100 {
		l.maxSwap = *w.MaxSwapPercent
	}
	if w.MinFreeDiskBytes != nil && *w.MinFreeDiskBytes > 0 {
		l.minFreeDisk = *w.MinFreeDiskBytes
	}
	return l
}

// HasMinMemory reports whether w names its own available-memory floor.
func HasMinMemory(w *assistantwire.AdmissionWindow) bool {
	return w != nil && w.MinMemoryBytes != nil && *w.MinMemoryBytes > 0
}

// StaticLimits resolves the lines that do not depend on time: the per-machine overrides where set, otherwise the hub
// lines for the hub's computer and the general lines for every other, with the OS-aware defaults underneath.
func StaticLimits(osName string, isHub bool, cfg assistantwire.AdmissionSettings) Limits {
	minMemory := ResolveMinMemoryBytes(osName, isHub, cfg.MinMemoryBytes, cfg.HubMinMemoryBytes, nil)
	auto := DynamicSlotsMode(cfg) == DynamicSlotsOn
	maxProcs := PositiveOrInt(cfg.MaxClaudeProcs, DefaultMaxClaudeProcs)
	if auto && cfg.MaxClaudeProcs == nil {
		maxProcs = AutoMaxClaudeProcs
	}
	if isHub {
		maxProcs = PositiveOrInt(cfg.HubMaxClaudeProcs, DefaultHubMaxClaudeProcs)
		if auto && cfg.HubMaxClaudeProcs == nil {
			maxProcs = AutoMaxClaudeProcs
		}
	}
	lim := NewLimits(minMemory, maxProcs,
		PositiveOrFloat(cfg.LoadPerCore, DefaultLoadPerCore),
		PercentOr(cfg.MaxSwapPercent, DefaultMaxSwapPercent),
		PositiveOr64(cfg.MinFreeDiskBytes, 0))
	return lim
}

// HubAsWorker reports whether automatic placement ranks the hub's computer with every other computer instead of
// using it only as the fallback when no online non-hub computer meets a task's hard constraints (off by default).
func HubAsWorker(cfg assistantwire.AdmissionSettings) bool {
	return cfg.HubAsWorker == proto.BoolTrue
}

// DynamicSlotsMode normalizes assistant.admission.dynamic_slots. An empty or unknown value falls
// back to shadow: the estimate is observable but cannot change an admission decision.
func DynamicSlotsMode(cfg assistantwire.AdmissionSettings) string {
	switch strings.ToLower(strings.TrimSpace(cfg.DynamicSlots)) {
	case DynamicSlotsOff:
		return DynamicSlotsOff
	case DynamicSlotsOn:
		return DynamicSlotsOn
	default:
		return DynamicSlotsShadow
	}
}

// SpillMode normalizes assistant.admission.spill. Overflow only acts while dynamic slot
// enforcement is on; shadow observation and off preserve the existing placement behavior.
func SpillMode(cfg assistantwire.AdmissionSettings) string {
	if DynamicSlotsMode(cfg) != DynamicSlotsOn {
		return SpillOff
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Spill)) {
	case SpillOnRefusal:
		return SpillOnRefusal
	default:
		return SpillOff
	}
}

// DefaultAdmissionDefaults returns the built-in default admission limits exposed by the settings API.
func DefaultAdmissionDefaults() assistantwire.AdmissionDefaults {
	return assistantwire.AdmissionDefaults{
		MinMemoryBytes:       DefaultMinMemoryBytes,
		HubMinMemoryBytes:    DefaultHubMinMemoryBytes,
		DarwinMinMemoryBytes: DefaultDarwinMinMemoryBytes,
		MaxClaudeProcs:       DefaultMaxClaudeProcs,
		HubMaxClaudeProcs:    DefaultHubMaxClaudeProcs,
		LoadPerCore:          DefaultLoadPerCore,
		MaxSwapPercent:       DefaultMaxSwapPercent,
	}
}

// staticOverlay applies the computer's own static lines over lim, leaving the lines it does not set.
// An explicit zero min_free_disk_bytes opts this computer out of any global free-disk line.
func staticOverlay(lim Limits, m assistantwire.MachineAdmission) Limits {
	w := assistantwire.AdmissionWindow{
		MinMemoryBytes: m.MinMemoryBytes,
		MaxClaudeProcs: m.MaxClaudeProcs,
		LoadPerCore:    m.LoadPerCore,
		MaxSwapPercent: m.MaxSwapPercent,
	}
	lim = lim.WithWindow(&w)
	if m.MinFreeDiskBytes != nil && *m.MinFreeDiskBytes >= 0 {
		lim.minFreeDisk = *m.MinFreeDiskBytes
	}
	return lim
}

// Effective is one computer's resolved lines at an instant, with where the zone came from.
type Effective struct {
	limits            Limits
	window            string
	timezone          string
	timezoneSource    string
	minMemoryExplicit bool
}

// Limits are the resolved lines.
func (e Effective) Limits() Limits { return e.limits }

// Window is the matched window's name ("" when none is active).
func (e Effective) Window() string { return e.window }

// Timezone is the zone the lines were evaluated in.
func (e Effective) Timezone() string { return e.timezone }

// TimezoneSource is where that zone came from (one of the Timezone* names).
func (e Effective) TimezoneSource() string { return e.timezoneSource }

// MinMemoryExplicit is true when the hub line, the computer's static line or an active window names the memory floor,
// so automatic selection must not raise it to the generic recommendation floor.
func (e Effective) MinMemoryExplicit() bool { return e.minMemoryExplicit }

// EffectiveLimits resolves the lines for one computer at now. Each line falls back in this order: the matched computer
// window, the computer's static line, the matched global window, the global (or hub) static line, the OS default.
func EffectiveLimits(cfg assistantwire.AdmissionSettings, machineID, osName string, isHub bool, nodeTimezone string,
	now time.Time, assistant *time.Location) Effective {
	over := cfg.Machines[machineID]
	loc, source := ResolveLocation("", over.Timezone, nodeTimezone, cfg.Timezone, assistant)
	globalWin, globalOK := MatchWindow(cfg.Windows, now, loc)
	machineWin, machineOK := MatchWindow(over.Windows, now, loc)
	lim := StaticLimits(osName, isHub, cfg)
	lim = lim.WithWindow(&globalWin)
	lim = staticOverlay(lim, over)
	lim = lim.WithWindow(&machineWin)
	out := Effective{limits: lim, timezone: loc.String(), timezoneSource: source,
		minMemoryExplicit: isHub || over.MinMemoryBytes != nil || HasMinMemory(&globalWin) || HasMinMemory(&machineWin)}
	if machineOK {
		out.window = machineWin.Name
		if machineWin.Timezone != "" {
			out.timezone, out.timezoneSource = machineWin.Timezone, TimezoneWindow
		}
	} else if globalOK {
		out.window = globalWin.Name
		if globalWin.Timezone != "" {
			out.timezone, out.timezoneSource = globalWin.Timezone, TimezoneWindow
		}
	}
	return out
}

// MachineView builds one settings-API machine row from its resolved lines and isolation tags.
func MachineView(id, name, osName string, isHub bool, eff Effective, dedicated []string) assistantwire.AdmissionMachineView {
	lim := eff.Limits()
	return assistantwire.AdmissionMachineView{
		ID: assistantwire.AdmissionMachineID(id), Name: name, OS: osName, IsHub: isHub,
		Effective: assistantwire.AdmissionEffective{
			MinMemoryBytes: lim.MinMemory(), MaxClaudeProcs: lim.MaxProcs(), LoadPerCore: lim.LoadPerCore(),
			MaxSwapPercent: lim.MaxSwap(), MinFreeDiskBytes: lim.MinFreeDisk(),
		},
		DedicatedCapabilities: dedicated,
		ActiveWindow:          eff.Window(), Timezone: eff.Timezone(), TimezoneSource: eff.TimezoneSource(),
	}
}

// DirectionCap resolves the direction line from the exact conversation id, the direction's
// displayed name, the knowledge-base project and finally the global value. Empty ids/names skip
// their map. Nil and zero mean unlimited.
func DirectionCap(cfg assistantwire.AdmissionSettings, direction, directionName, project string) int {
	if direction != "" {
		if cap, ok := cfg.DirectionCapByDirection[direction]; ok && cap > 0 {
			return cap
		}
		if directionName != "" {
			if cap, ok := cfg.DirectionCapByDirection[directionName]; ok && cap > 0 {
				return cap
			}
		}
	}
	if cap, ok := cfg.DirectionCapByProject[project]; ok && cap > 0 {
		return cap
	}
	if cfg.DirectionCap != nil && *cfg.DirectionCap > 0 {
		return *cfg.DirectionCap
	}
	return DefaultDirectionCap
}

// ValidateDynamic validates the dynamic-slot, spill and repository-path additions. Empty values
// select the defaults; unknown mode spellings are rejected rather than silently changing
// admission behavior.
func ValidateDynamic(cfg assistantwire.AdmissionSettings) error {
	switch strings.ToLower(strings.TrimSpace(cfg.DynamicSlots)) {
	case "", DynamicSlotsOff, DynamicSlotsShadow, DynamicSlotsOn:
	default:
		return fmt.Errorf("dynamic_slots must be one of off, shadow, on")
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Spill)) {
	case "", SpillOff, SpillOnRefusal:
	default:
		return fmt.Errorf("spill must be off or on_refusal; proactive is not available yet")
	}
	for remote, machines := range cfg.RepoPaths {
		if strings.TrimSpace(remote) == "" {
			return fmt.Errorf("repo_paths entries need a repository remote")
		}
		if len(machines) == 0 {
			return fmt.Errorf("repo_paths for %q needs at least one computer path", remote)
		}
		for machine, path := range machines {
			if strings.TrimSpace(machine) == "" || strings.TrimSpace(path) == "" {
				return fmt.Errorf("repo_paths for %q needs a computer id and a non-empty path", remote)
			}
		}
	}
	return nil
}

// ValidateSettings rejects negative direction_cap and other explicitly non-positive lines rather than letting the
// positiveOr* fallbacks silently ignore them, keeps every map key non-empty so a setting cannot carry dead entries,
// and validates every time window (schedule.go).
func ValidateSettings(cfg assistantwire.AdmissionSettings) error {
	if err := ValidateDynamic(cfg); err != nil {
		return err
	}
	bad := func(field string) error { return fmt.Errorf("%s must be a positive number when set", field) }
	if cfg.LoadPerCore != nil && *cfg.LoadPerCore <= 0 {
		return bad("load_per_core")
	}
	if cfg.DirectionCap != nil && *cfg.DirectionCap < 0 {
		return fmt.Errorf("direction_cap must be a non-negative number when set")
	}
	if cfg.MinMemoryBytes != nil && *cfg.MinMemoryBytes <= 0 {
		return bad("min_memory_bytes")
	}
	if cfg.MaxClaudeProcs != nil && *cfg.MaxClaudeProcs <= 0 {
		return bad("max_claude_procs")
	}
	if cfg.MinFreeDiskBytes != nil && *cfg.MinFreeDiskBytes < 0 {
		return fmt.Errorf("min_free_disk_bytes must be a non-negative number when set")
	}
	if cfg.HubMinMemoryBytes != nil && *cfg.HubMinMemoryBytes <= 0 {
		return bad("hub_min_memory_bytes")
	}
	if cfg.HubMaxClaudeProcs != nil && *cfg.HubMaxClaudeProcs <= 0 {
		return bad("hub_max_claude_procs")
	}
	if cfg.RuntimeBusyMaxWaitMinutes != nil && *cfg.RuntimeBusyMaxWaitMinutes <= 0 {
		return bad("runtime_busy_max_wait_minutes")
	}
	if err := ValidateTimezone(cfg.Timezone, "timezone"); err != nil {
		return err
	}
	if err := ValidateWindows(cfg.Windows, "windows"); err != nil {
		return err
	}
	for k, cap := range cfg.DirectionCapByDirection {
		if strings.TrimSpace(k) == "" || cap <= 0 {
			return fmt.Errorf("direction_cap_by_direction entries need a non-empty direction id or name and a positive cap")
		}
	}
	for k, cap := range cfg.DirectionCapByProject {
		if strings.TrimSpace(k) == "" || cap <= 0 {
			return fmt.Errorf("direction_cap_by_project entries need a non-empty project slug and a positive cap")
		}
	}
	names, members := map[string]bool{}, map[string]string{}
	for _, g := range cfg.LauncherGroups {
		name := strings.TrimSpace(g.Name)
		if name == "" || g.Cap <= 0 || len(g.Launchers) == 0 {
			return fmt.Errorf("launcher_groups entries need a name, at least one launcher and a positive cap")
		}
		if names[name] {
			return fmt.Errorf("launcher_groups: the name %q is used twice", name)
		}
		names[name] = true
		if g.QuotaPool != nil && !g.QuotaPool.Valid() {
			return fmt.Errorf("launcher_groups: quota_pool needs a usage source ID and provider claude or codex")
		}
		for _, l := range g.Launchers {
			l = strings.TrimSpace(l)
			if l == "" {
				return fmt.Errorf("launcher_groups: %q lists an empty launcher name", name)
			}
			if other, ok := members[l]; ok {
				return fmt.Errorf("launcher_groups: launcher %q is in both %q and %q; a launcher belongs to one group", l, other, name)
			}
			members[l] = name
		}
	}
	for id, m := range cfg.Machines {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("machines entries need a machine id")
		}
		if m.MinMemoryBytes != nil && *m.MinMemoryBytes <= 0 {
			return bad("machines.min_memory_bytes")
		}
		if m.MaxClaudeProcs != nil && *m.MaxClaudeProcs <= 0 {
			return bad("machines.max_claude_procs")
		}
		if m.LoadPerCore != nil && *m.LoadPerCore <= 0 {
			return bad("machines.load_per_core")
		}
		if m.MinFreeDiskBytes != nil && *m.MinFreeDiskBytes < 0 {
			return fmt.Errorf("machines.min_free_disk_bytes must be a non-negative number when set")
		}
		if err := ValidateDedicatedCapabilities(m.DedicatedCapabilities, "machines."+id+".dedicated_capabilities"); err != nil {
			return err
		}
		if err := ValidateTimezone(m.Timezone, "machines."+id+".timezone"); err != nil {
			return err
		}
		if err := ValidateWindows(m.Windows, "machines."+id+".windows"); err != nil {
			return err
		}
	}
	return nil
}
