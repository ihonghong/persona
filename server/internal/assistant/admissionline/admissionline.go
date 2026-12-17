// Package admissionline holds pure pieces of the execution-agent admission gate's lines (assistant/admission.go):
// OS-aware defaults (#22207), how a setting's value falls back to its default, how the swap line judges a reading
// (#16757, #18742), and how bytes read in a refusal. It moved out of the assistant root package unchanged, so the root
// stays within its ratchet (#23413; docs/server/architecture.md "The assistant root package").
//
//persona:layer library
package admissionline

import (
	"cmp"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultLoadPerCore refuses non-macOS starts when load1 exceeds cores times this (4 by default).
	DefaultLoadPerCore = 4.0
	// DefaultMaxSwapPercent is the swap line (#16757): a computer whose swap is at least this full while less than
	// 1/SwapFreeShare of its memory is available takes no new Agent.
	DefaultMaxSwapPercent = 80.0
	// SwapFreeShare: the swap line applies while available memory is under total / SwapFreeShare.
	SwapFreeShare = 4
	// DarwinSwapBudgetNum / DarwinSwapBudgetDen is the fraction of physical memory used as the swap
	// reference ceiling on macOS (2/5 = 40% of RAM, #18742). Unlike Linux's fixed swap partition, macOS creates and
	// reclaims /System/Volumes/VM/swapfile* dynamically in 1 GiB blocks right above swap_used, so swap_used / swap_total
	// stays above 80% during ordinary use and can even rise when swap drops. Scaling max_swap_percent against 2/5 of
	// physical RAM keeps the default 80% line at 32% of RAM (e.g. 5.1 GiB on 16 GiB, 11.5 GiB on 36 GiB), preserving
	// #16757's protection against heavy swapping while staying monotonic in swap_used.
	DarwinSwapBudgetNum = 2
	DarwinSwapBudgetDen = 5

	DefaultMinMemoryBytes       = int64(2) * 1024 * 1024 * 1024        // 2 GiB (non-macOS worker)
	DefaultHubMinMemoryBytes    = int64(2.5 * float64(1024*1024*1024)) // 2.5 GiB (non-macOS hub)
	DefaultDarwinMinMemoryBytes = int64(4) * 1024 * 1024 * 1024        // 4 GiB (macOS default, #22207)
)

// NormalizeOS returns a lowercase trimmed OS token ("darwin", "linux", "windows", or "").
func NormalizeOS(osName string) string {
	return strings.ToLower(strings.TrimSpace(osName))
}

// IsDarwin reports whether osName refers to macOS.
func IsDarwin(osName string) bool {
	return NormalizeOS(osName) == "darwin"
}

// EnforcesLoadGate reports whether the hard 1-minute load-per-core admission refusal applies on osName.
// macOS skips the hard 1-minute load refusal (#22207) because vm.loadavg spikes from background efficiency-core
// queues, indexing, and sleep/wake bursts even when CPU capacity and free memory are healthy; load per core remains
// a low-priority tie-breaker during automatic selection.
func EnforcesLoadGate(osName string) bool {
	return !IsDarwin(osName)
}

// ResolveMinMemoryBytes resolves the effective available-memory floor for one machine:
//   - per-machine override wins when positive;
//   - otherwise the hub machine uses hubMin when positive, falling back to 4 GiB on macOS or 2.5 GiB elsewhere;
//   - non-hub machines use globalMin when positive, falling back to 4 GiB on macOS or 2 GiB elsewhere.
func ResolveMinMemoryBytes(osName string, isHub bool, globalMin, hubMin, machineMin *int64) int64 {
	if machineMin != nil && *machineMin > 0 {
		return *machineMin
	}
	if isHub {
		if hubMin != nil && *hubMin > 0 {
			return *hubMin
		}
		if IsDarwin(osName) {
			return DefaultDarwinMinMemoryBytes
		}
		return DefaultHubMinMemoryBytes
	}
	if globalMin != nil && *globalMin > 0 {
		return *globalMin
	}
	if IsDarwin(osName) {
		return DefaultDarwinMinMemoryBytes
	}
	return DefaultMinMemoryBytes
}

// PositiveOr64 is *v when it is set and positive, def otherwise.
func PositiveOr64(v *int64, def int64) int64 {
	if v != nil && *v > 0 {
		return *v
	}
	return def
}

// PositiveOrInt is *v when it is set and positive, def otherwise.
func PositiveOrInt(v *int, def int) int {
	if v != nil && *v > 0 {
		return *v
	}
	return def
}

// PositiveOrFloat is *v when it is set and positive, def otherwise.
func PositiveOrFloat(v *float64, def float64) float64 {
	if v != nil && *v > 0 {
		return *v
	}
	return def
}

// PercentOr is v when it is a percentage in (0, 100], def otherwise.
func PercentOr(v *float64, def float64) float64 {
	if v != nil && *v > 0 && *v <= 100 {
		return *v
	}
	return def
}

// Swap evaluates the swap admission line (#16757, #18742) for a computer on os (lowercase) with available and
// memTotal bytes of memory and swapUsed of swapTotal bytes of swap: the refusal's i18n key and arguments, or "" when
// the line passes. Fixed-swap systems (Linux, Windows) compare swap_used against swap_total. On macOS, vm.swapusage
// reports dynamically allocated 1 GiB swapfiles whose total stays just above used, so swap_used is compared against
// maxSwap% of the RAM-based swap budget (2/5 of physical RAM, giving 32% of RAM at the default 80%). Both paths require
// available memory under a quarter of RAM and skip missing or out-of-range swap readings (swapTotal == 0).
func Swap(os string, available, memTotal, swapUsed, swapTotal int64, maxSwap float64) (string, i18n.Args) {
	os = strings.ToLower(strings.TrimSpace(os))
	if swapTotal <= 0 || swapUsed < 0 || swapUsed > swapTotal || available >= memTotal/SwapFreeShare {
		return "", nil
	}
	if os == "darwin" {
		if float64(swapUsed)*100*DarwinSwapBudgetDen <
			maxSwap*DarwinSwapBudgetNum*float64(memTotal) {
			return "", nil
		}
		limit := int64(math.Round(float64(memTotal) * DarwinSwapBudgetNum * maxSwap / (100 * DarwinSwapBudgetDen)))
		return "assistant-tasks.admission_swap_memory", i18n.Args{
			"used":      HumanBytes(swapUsed),
			"percent":   int(swapUsed * 100 / memTotal),
			"memory":    HumanBytes(memTotal),
			"limit":     HumanBytes(limit),
			"available": HumanBytes(available),
		}
	}
	if float64(swapUsed)*100 < maxSwap*float64(swapTotal) {
		return "", nil
	}
	return "assistant-tasks.admission_swap", i18n.Args{
		"percent":   int(swapUsed * 100 / swapTotal),
		"used":      HumanBytes(swapUsed),
		"total":     HumanBytes(swapTotal),
		"available": HumanBytes(available),
	}
}

const (
	// FreeDiskKey is the i18n refusal key when a computer has a writable disk below min_free_disk_bytes.
	FreeDiskKey = "assistant-tasks.admission_disk"
	// FreeDiskUnknownKey is the i18n refusal key when min_free_disk_bytes is set but the computer reported no valid
	// writable disk reading in sample.Disks.
	FreeDiskUnknownKey = "assistant-tasks.admission_disk_unknown"
)

// FreeDisk evaluates the optional free-disk admission line (min_free_disk_bytes): a start is refused while any
// writable disk the computer reported, whatever it holds, has less free space than limit (naming the disk with the
// least free space), or when limit > 0 and no valid writable disk reading (Total > 0) was reported in disks.
// Without a line (limit <= 0), it returns "", nil.
func FreeDisk(disks []proto.DiskSpace, limit int64) (string, i18n.Args) {
	if limit <= 0 {
		return "", nil
	}
	hasValid := false
	var low *proto.DiskSpace
	for i := range disks {
		d := &disks[i]
		if d.Total <= 0 {
			continue
		}
		hasValid = true
		if d.Free < limit && (low == nil || d.Free < low.Free) {
			low = d
		}
	}
	if !hasValid {
		return FreeDiskUnknownKey, i18n.Args{"limit": HumanBytes(limit)}
	}
	if low == nil {
		return "", nil
	}
	return FreeDiskKey, i18n.Args{
		"mount": low.Mount,
		"free":  HumanBytes(max(low.Free, 0)),
		"limit": HumanBytes(limit),
	}
}

// HumanBytes renders a byte size with binary units for the denial sentences; units are language-neutral.
func HumanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value, symbol := float64(n), ""
	for _, s := range []string{"KiB", "MiB", "GiB", "TiB"} {
		value /= unit
		symbol = s
		if value < unit {
			break
		}
	}
	return fmt.Sprintf("%.1f %s", value, symbol)
}

// CheckPlatformConstraints verifies kernel-enforced OS and built-in platform/toolchain capability tags for a candidate
// computer. Unknown capability tags pass through because custom inventory belongs to the extension layer.
func CheckPlatformConstraints(machineLabel, osName, arch string, isHub bool, requiredOS string, capabilities []string) (string, i18n.Args, error) {
	osNorm := strings.ToLower(strings.TrimSpace(osName))
	archNorm := strings.ToLower(strings.TrimSpace(arch))
	reqOS := strings.ToLower(strings.TrimSpace(requiredOS))
	if reqOS != "" && osNorm != reqOS {
		return "os_mismatch", i18n.Args{"required": reqOS, "actual": cmp.Or(osNorm, "unknown")},
			fmt.Errorf("computer %q does not match required os %q", machineLabel, reqOS)
	}
	for _, rawCap := range capabilities {
		capTag := strings.ToLower(strings.TrimSpace(rawCap))
		switch capTag {
		case "darwin", "macos", "xcode", "ios", "xcodebuild", "simctl":
			if osNorm != "darwin" {
				return "capability_mismatch", i18n.Args{"capability": capTag},
					fmt.Errorf("computer %q lacks capability %q (requires darwin)", machineLabel, capTag)
			}
		case "linux":
			if osNorm != "linux" {
				return "capability_mismatch", i18n.Args{"capability": capTag},
					fmt.Errorf("computer %q lacks capability %q (requires linux)", machineLabel, capTag)
			}
		case "windows":
			if osNorm != "windows" {
				return "capability_mismatch", i18n.Args{"capability": capTag},
					fmt.Errorf("computer %q lacks capability %q (requires windows)", machineLabel, capTag)
			}
		case "arm64", "aarch64":
			if archNorm != "arm64" {
				return "capability_mismatch", i18n.Args{"capability": capTag},
					fmt.Errorf("computer %q lacks capability %q (requires arm64)", machineLabel, capTag)
			}
		case "amd64", "x86_64":
			if archNorm != "amd64" {
				return "capability_mismatch", i18n.Args{"capability": capTag},
					fmt.Errorf("computer %q lacks capability %q (requires amd64)", machineLabel, capTag)
			}
		case "hub":
			if !isHub {
				return "capability_mismatch", i18n.Args{"capability": capTag},
					fmt.Errorf("computer %q lacks capability %q", machineLabel, capTag)
			}
		}
	}
	return "", nil, nil
}

// ProblemKeys words the machine-health line by the problem's kind.
var ProblemKeys = map[proto.MachineProblemKind]string{
	proto.ProblemDisk:      "assistant-tasks.admission_disk_full",
	proto.ProblemProcesses: "assistant-tasks.admission_out_of_processes",
	proto.ProblemOpenFiles: "assistant-tasks.admission_out_of_files",
}

// DirectionLineClear reports whether an in-flight count is below a positive direction cap. A non-positive cap
// returns false because the queue's unlimited case is handled by its caller before this check.
func DirectionLineClear(inFlight, limit int) bool {
	return limit > 0 && inFlight < limit
}

// ResourceRefusal reports whether key is a machine resource line whose reading can change while
// the task waits, so the queue may re-evaluate it before the normal retry time.
func ResourceRefusal(key string) bool {
	switch key {
	case "assistant-tasks.admission_memory", "assistant-tasks.admission_slots",
		"assistant-tasks.admission_swap", "assistant-tasks.admission_swap_memory",
		"assistant-tasks.admission_load", FreeDiskKey, FreeDiskUnknownKey:
		return true
	}
	return false
}

// NormalizePlatformConstraints validates and normalizes optional OS, workload, and capability tags.
func NormalizePlatformConstraints(osName, workload string, capabilities []string, maxCapabilities, maxTagRunes int) (string, string, []string, error) {
	outOS := strings.ToLower(strings.TrimSpace(osName))
	outWorkload := strings.ToLower(strings.TrimSpace(workload))
	switch outOS {
	case "", "linux", "darwin", "windows":
	default:
		return "", "", nil, fmt.Errorf("placement_constraints.os %q must be linux, darwin, or windows", osName)
	}
	switch outWorkload {
	case "", "light", "standard", "heavy":
	default:
		return "", "", nil, fmt.Errorf("placement_constraints.workload %q must be light, standard, or heavy", workload)
	}
	if len(capabilities) > maxCapabilities {
		return "", "", nil, fmt.Errorf("placement_constraints.capabilities accepts at most %d items", maxCapabilities)
	}
	var outCaps []string
	if len(capabilities) > 0 {
		seen := make(map[string]bool, len(capabilities))
		for _, raw := range capabilities {
			v := strings.ToLower(strings.TrimSpace(raw))
			if v == "" {
				continue
			}
			if utf8.RuneCountInString(v) > maxTagRunes {
				return "", "", nil, fmt.Errorf("placement_constraints.capabilities entry exceeds %d characters", maxTagRunes)
			}
			if !seen[v] {
				seen[v] = true
				outCaps = append(outCaps, v)
			}
		}
	}
	return outOS, outWorkload, outCaps, nil
}
