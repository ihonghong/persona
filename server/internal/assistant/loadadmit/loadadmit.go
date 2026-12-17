// Package loadadmit computes how many new execution-agent slots a computer and a fleet can absorb.
// It is a pure rule layer: callers supply the machine facts they already read from the resource
// snapshot, the resolved admission floor and the recent-start reservations. Nothing here performs
// I/O, reads a clock or keeps per-machine state (except the optional process-wide reservation
// ledger used by the assistant root package).
//
// The dynamic line is deliberately separate from the existing hard admission lines. The hard
// lines still decide whether a machine is eligible at all; this package only answers how many
// additional starts the current headroom supports and whether another computer is materially
// less loaded.
//
//persona:layer library
package loadadmit

import (
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// GiB is one binary gibibyte, the unit of every budget and threshold below.
	GiB int64 = 1 << 30

	// WorkloadLight, WorkloadStandard and WorkloadHeavy are the closed workload names accepted
	// in placement_constraints.workload.
	WorkloadLight    = "light"
	WorkloadStandard = "standard"
	WorkloadHeavy    = "heavy"

	// MemoryLightBytes is the light per-slot memory budget (1 GiB).
	MemoryLightBytes int64 = GiB
	// MemoryStandardBytes is the standard per-slot memory budget (2.5 GiB).
	MemoryStandardBytes int64 = 5 * GiB / 2
	// MemoryHeavyBytes is the heavy per-slot memory budget (6 GiB).
	MemoryHeavyBytes int64 = 6 * GiB

	// CPULightCores is the light per-slot CPU budget (0.5 core).
	CPULightCores = 0.5
	// CPUStandardCores is the standard per-slot CPU budget (1 core).
	CPUStandardCores = 1.0
	// CPUHeavyCores is the heavy per-slot CPU budget (2 cores).
	CPUHeavyCores = 2.0

	// DiskSlotBytes is the free-disk headroom required for one slot (10 GiB).
	DiskSlotBytes int64 = 10 * GiB
	// MacTargetLoadPerCore permits 1.5 units of load per core on macOS.
	MacTargetLoadPerCore = 1.5
	// DefaultTargetLoadPerCore permits one unit of load per core on other platforms.
	DefaultTargetLoadPerCore = 1.0
	// LoadSampleCount is the number of most recent samples averaged for debouncing.
	LoadSampleCount = 3
	// SwapFreeShare mirrors the hard swap line: below total/4 available memory, swap pressure
	// starts throttling new slots.
	SwapFreeShare = 4
	// SwapPressureStartPercent is the swap reading at which the pressure factor is 1.
	SwapPressureStartPercent = 50.0
	// DefaultMaxSwapPercent is the existing hard swap ceiling and the factor's zero point.
	DefaultMaxSwapPercent = 80.0

	// ReservationWindow is the startup warm-up during which a just-admitted task is still
	// reserved against the memory sample. Afterwards the measured memory includes it.
	ReservationWindow = 120 * time.Second

	// DispatchDefaultLimit is the configured dispatch cap used when the setting names none.
	DispatchDefaultLimit = 3
	// DispatchMaxLimit is the highest fleet-headroom limit the automatic rule may advertise.
	DispatchMaxLimit = 12
	// ProactiveSpillGap is the slot advantage another machine needs before a movable task is
	// moved away from a machine that could still take it.
	ProactiveSpillGap = 2
)

// Mode values for assistant.admission.dynamic_slots.
const (
	ModeOff    = "off"
	ModeShadow = "shadow"
	ModeOn     = "on"
)

// Spill values for assistant.admission.spill.
const (
	SpillOff       = "off"
	SpillOnRefusal = "on_refusal"
	SpillProactive = "proactive"
)

// Dispatch basis values advertised to dispatch_start / a2a_sessions.
const (
	BasisConfigured    = "configured"
	BasisFleetHeadroom = "fleet_headroom"
)

// Budget is one workload's per-slot memory and CPU allowance.
type Budget struct {
	memoryBytes int64
	cpuCores    float64
}

// MemoryBytes is the per-slot memory allowance in bytes.
func (b Budget) MemoryBytes() int64 { return b.memoryBytes }

// CPUCores is the per-slot CPU allowance in cores.
func (b Budget) CPUCores() float64 { return b.cpuCores }

// BudgetFor resolves a workload name. Unknown and empty values use the standard budget, which is
// also the default when a task names no workload.
func BudgetFor(workload string) Budget {
	switch strings.ToLower(strings.TrimSpace(workload)) {
	case WorkloadLight:
		return Budget{memoryBytes: MemoryLightBytes, cpuCores: CPULightCores}
	case WorkloadHeavy:
		return Budget{memoryBytes: MemoryHeavyBytes, cpuCores: CPUHeavyCores}
	default:
		return Budget{memoryBytes: MemoryStandardBytes, cpuCores: CPUStandardCores}
	}
}

// DefaultMemoryFloor returns the built-in available-memory floor for an OS and whether the
// machine is the hub's own computer. Callers with a resolved user or window override pass that
// value in Input.MemoryFloorBytes instead.
func DefaultMemoryFloor(osName string, isHub bool) int64 {
	if strings.EqualFold(strings.TrimSpace(osName), "darwin") {
		return 4 * GiB
	}
	if isHub {
		return MemoryStandardBytes
	}
	return 2 * GiB
}

// Input is the resource and reservation facts for one machine. Use the With* builders from other
// packages; fields stay unexported under the server's exported-record rule. A nil load means the
// platform reports none and does not limit CPU slots; a nil disk reading is unlimited. A zero
// memory floor selects the OS default, a negative floor disables it.
type Input struct {
	osName          string
	isHub           bool
	cores           int
	load1           *float64
	loadSamples     []float64
	available       int64
	totalMemory     int64
	memoryFloor     int64
	inFlightMemory  int64
	reservedMemory  int64
	swapUsed        int64
	swapTotal       int64
	swapUsedPercent float64
	maxSwapPercent  float64
	diskFree        *int64
	workload        string
}

// WithOS sets the lowercase OS name ("darwin" selects the 1.5 macOS load target and swap budget).
func (in Input) WithOS(v string) Input { in.osName = v; return in }

// WithHub marks the hub's own computer for the built-in memory floor.
func (in Input) WithHub(v bool) Input { in.isHub = v; return in }

// WithCores sets the reported core count.
func (in Input) WithCores(v int) Input { in.cores = v; return in }

// WithLoad1 sets the current 1-minute load; nil means unreported.
func (in Input) WithLoad1(v *float64) Input { in.load1 = v; return in }

// WithLoadSamples supplies recent oldest-first load samples for EMA smoothing.
func (in Input) WithLoadSamples(v []float64) Input { in.loadSamples = v; return in }

// WithMemory sets available and total memory bytes.
func (in Input) WithMemory(available, total int64) Input {
	in.available, in.totalMemory = available, total
	return in
}

// WithMemoryFloor sets the resolved floor; zero chooses the OS default and a negative value disables it.
func (in Input) WithMemoryFloor(v int64) Input { in.memoryFloor = v; return in }

// WithReservedMemory sets the already-computed startup reservation.
func (in Input) WithReservedMemory(v int64) Input { in.inFlightMemory = v; return in }

// WithSwap sets raw swap bytes.
func (in Input) WithSwap(used, total int64) Input { in.swapUsed, in.swapTotal = used, total; return in }

// WithSwapUsedPercent sets an already platform-normalized swap-used percentage.
func (in Input) WithSwapUsedPercent(v float64) Input { in.swapUsedPercent = v; return in }

// WithMaxSwapPercent sets the hard swap ceiling used by the pressure factor.
func (in Input) WithMaxSwapPercent(v float64) Input { in.maxSwapPercent = v; return in }

// WithDiskFree sets the effective free-disk bytes; nil means unreported and unlimited.
func (in Input) WithDiskFree(v *int64) Input { in.diskFree = v; return in }

// WithWorkload selects light, standard or heavy budgets.
func (in Input) WithWorkload(v string) Input { in.workload = v; return in }

// Facts and MachineFacts are descriptive aliases for Input.
type Facts = Input
type MachineFacts = Input

// Result is the slot calculation's intermediate values. Unlimited is used for an unknown CPU or
// disk reading; Total is the number of slots that may newly start.
type Result struct {
	memorySlots int
	cpuSlots    int
	diskSlots   int
	swapFactor  float64
	load1       float64
	total       int
	limitedBy   string
}

// MemorySlots is the memory-bottleneck slot count.
func (r Result) MemorySlots() int { return r.memorySlots }

// CPUSlots is the CPU-bottleneck slot count.
func (r Result) CPUSlots() int { return r.cpuSlots }

// DiskSlots is the disk-bottleneck slot count.
func (r Result) DiskSlots() int { return r.diskSlots }

// SwapFactor is the pressure multiplier applied after the minimum resource count.
func (r Result) SwapFactor() float64 { return r.swapFactor }

// Load1 is the smoothed load value used by the CPU line.
func (r Result) Load1() float64 { return r.load1 }

// Total is the number of new slots supported.
func (r Result) Total() int { return r.total }

// Slots is an alias for Total.
func (r Result) Slots() int { return r.total }

// LimitedBy names the binding resource ("memory", "cpu" or "disk").
func (r Result) LimitedBy() string { return r.limitedBy }

// Slots is a shorthand for Evaluate(in).Total().
func Slots(in Input) int { return Evaluate(in).Total() }

// FreeSlots and AvailableSlots are aliases for Slots.
func FreeSlots(in Input) int      { return Slots(in) }
func AvailableSlots(in Input) int { return Slots(in) }

// Evaluate applies the memory, CPU and disk budgets, then the swap pressure factor. The hard
// admission lines (stale samples, cores, ambiguous memory, swap refusal, free-disk floor, health
// and launcher pools) are intentionally not duplicated here.
func Evaluate(in Input) Result {
	budget := BudgetFor(in.workload)
	floor := in.memoryFloor
	if floor == 0 {
		floor = DefaultMemoryFloor(in.osName, in.isHub)
	} else if floor < 0 {
		floor = 0
	}
	reserved := max(in.inFlightMemory, in.reservedMemory, 0)
	mem := MemorySlots(in.available, floor, reserved, budget.memoryBytes)

	load, hasLoad := smoothedLoad(in)
	cpu := UnlimitedSlots
	if hasLoad && in.cores > 0 {
		target := DefaultTargetLoadPerCore
		if strings.EqualFold(strings.TrimSpace(in.osName), "darwin") {
			target = MacTargetLoadPerCore
		}
		cpu = CPUSlots(in.cores, target, load, budget.cpuCores)
	} else if in.cores <= 0 {
		cpu = 0
	}
	disk := DiskSlots(in.diskFree)
	factor := SwapPressureFactor(in.osName, in.available, in.totalMemory,
		in.swapUsed, in.swapTotal, in.swapUsedPercent, in.maxSwapPercent)
	limited := "memory"
	minimum := mem
	if cpu < minimum {
		minimum, limited = cpu, "cpu"
	}
	if disk < minimum {
		minimum, limited = disk, "disk"
	}
	total := int(math.Floor(float64(minimum) * factor))
	if total < 0 {
		total = 0
	}
	if minimum == UnlimitedSlots {
		// Cores <= 0 already set CPU to zero, so this only guards an impossible all-unlimited
		// combination with a non-positive memory budget.
		total = 0
	}
	return Result{memorySlots: mem, cpuSlots: cpu, diskSlots: disk, swapFactor: factor,
		load1: load, total: total, limitedBy: limited}
}

// UnlimitedSlots is the sentinel used when a resource does not report a reading.
const UnlimitedSlots = 1 << 20

// MemorySlots returns floor((available-floor-reserved)/perSlot), clamped at zero. perSlot must be
// positive; an invalid budget yields zero rather than a division by zero.
func MemorySlots(available, floor, reserved, perSlot int64) int {
	if perSlot <= 0 {
		return 0
	}
	headroom := available - max(floor, 0) - max(reserved, 0)
	if headroom <= 0 {
		return 0
	}
	return int(headroom / perSlot)
}

// CPUSlots returns floor((cores*targetLoad-load)/perSlot), clamped at zero. A nil/unreported load
// is represented by hasLoad=false in Evaluate; this function always has a numeric load.
func CPUSlots(cores int, targetLoad, load, perSlot float64) int {
	if cores <= 0 || perSlot <= 0 || targetLoad <= 0 {
		return 0
	}
	headroom := float64(cores)*targetLoad - load
	if headroom <= 0 {
		return 0
	}
	return int(math.Floor(headroom / perSlot))
}

// DiskSlots returns floor(free/10GiB). A nil reading means "not reported" and is unlimited; a
// non-positive free value yields zero.
func DiskSlots(free *int64) int {
	if free == nil {
		return UnlimitedSlots
	}
	if *free <= 0 {
		return 0
	}
	return int(*free / DiskSlotBytes)
}

// SwapPressureFactor throttles new starts as swap approaches the hard ceiling. When at least a
// quarter of memory is available the factor is 1. Otherwise it interpolates from 1 at 50% swap
// used to 0 at maxSwap (default 80%). For macOS the existing RAM-based swap budget is used so
// dynamically sized swapfiles do not make the factor collapse at ordinary usage.
func SwapPressureFactor(osName string, available, totalMemory, swapUsed, swapTotal int64, swapUsedPercent, maxSwap float64) float64 {
	if totalMemory > 0 && available >= totalMemory/SwapFreeShare {
		return 1
	}
	if maxSwap <= SwapPressureStartPercent || maxSwap > 100 {
		maxSwap = DefaultMaxSwapPercent
	}
	used := swapUsedPercent
	if used <= 0 && swapTotal > 0 {
		if strings.EqualFold(strings.TrimSpace(osName), "darwin") && totalMemory > 0 {
			used = float64(swapUsed) * 100 / (float64(totalMemory) * 0.4)
		} else {
			used = float64(swapUsed) * 100 / float64(swapTotal)
		}
	}
	if used <= SwapPressureStartPercent {
		return 1
	}
	if used >= maxSwap {
		return 0
	}
	f := (maxSwap - used) / (maxSwap - SwapPressureStartPercent)
	return math.Max(0, math.Min(1, f))
}

// SwapFactor is the percentage-only form of SwapPressureFactor for callers that already resolved
// the platform's effective swap-used percentage.
func SwapFactor(available, totalMemory int64, swapUsedPercent, maxSwapPercent float64) float64 {
	return SwapPressureFactor("", available, totalMemory, 0, 1, swapUsedPercent, maxSwapPercent)
}

// SwapCoefficient is an alias for SwapFactor.
func SwapCoefficient(available, totalMemory int64, swapUsedPercent, maxSwapPercent float64) float64 {
	return SwapFactor(available, totalMemory, swapUsedPercent, maxSwapPercent)
}

// SmoothLoad returns the exponential moving average of the last three samples, seeded with the
// oldest sample and smoothed with alpha 0.5. Samples must be oldest first; non-finite and negative
// values are ignored. It returns 0 when no usable sample exists.
func SmoothLoad(samples []float64) float64 {
	clean := make([]float64, 0, len(samples))
	for _, v := range samples {
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
			clean = append(clean, v)
		}
	}
	if len(clean) == 0 {
		return 0
	}
	if len(clean) > LoadSampleCount {
		clean = clean[len(clean)-LoadSampleCount:]
	}
	ema := clean[0]
	for _, v := range clean[1:] {
		ema = 0.5*v + 0.5*ema
	}
	return ema
}

// SmoothedLoad is an alias for SmoothLoad.
func SmoothedLoad(samples []float64) float64 { return SmoothLoad(samples) }

func smoothedLoad(in Input) (float64, bool) {
	if len(in.loadSamples) > 0 {
		return SmoothLoad(in.loadSamples), true
	}
	if in.load1 != nil && !math.IsNaN(*in.load1) && !math.IsInf(*in.load1, 0) {
		return math.Max(0, *in.load1), true
	}
	return 0, false
}

// DispatchLimit applies the fleet-headroom rule. The configured value is the floor and 12 is the
// ceiling; half of the fleet's total new slots can raise the limit. A non-positive configured
// value means the default 3. The basis reports whether headroom raised it above the configured
// value.
func DispatchLimit(configured, fleetFreeSlots int) (limit int, basis string) {
	if configured <= 0 {
		configured = DispatchDefaultLimit
	}
	raised := configured
	if fleetFreeSlots > 0 {
		raised = max(configured, fleetFreeSlots/2)
	}
	upper := max(DispatchMaxLimit, configured)
	limit = min(raised, upper)
	basis = BasisConfigured
	if limit > configured {
		basis = BasisFleetHeadroom
	}
	return limit, basis
}

// ShouldSpill decides whether a movable task should leave the named machine. on_refusal acts only
// after the target refused; proactive also acts when the target can take the task but the best
// eligible alternative has at least ProactiveSpillGap more slots.
func ShouldSpill(mode string, refused bool, targetSlots, bestSlots int, movable bool) bool {
	if !movable || bestSlots <= 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case SpillOnRefusal:
		return refused
	case SpillProactive:
		if refused {
			return true
		}
		return bestSlots-targetSlots >= ProactiveSpillGap
	default:
		return false
	}
}

// Movable reports whether the spill rule may leave the named computer. Machine-local workspaces and an explicit
// fixed policy are immovable. The empty policy stays eligible for this spill-only decision even though
// placement.IsFixed treats it as fixed for quota and launcher health; callers apply both rules.
func Movable(policy string, localBound bool) bool {
	return !localBound && !strings.EqualFold(strings.TrimSpace(policy), "fixed")
}

// RepoPaths maps a canonical repository remote to each machine's checkout path. The outer key is
// the remote (URL or host/path form), the inner key is the machine id or name.
type RepoPaths map[string]map[string]string

// NormalizeRemote canonicalizes common Git remote spellings so an https URL, an scp-style SSH
// URL and the host/path form reported by git.status match one key. Credentials and a trailing .git
// suffix are removed.
func NormalizeRemote(remote string) string {
	r := strings.TrimSpace(remote)
	if r == "" {
		return ""
	}
	if i := strings.Index(r, "://"); i >= 0 {
		r = r[i+3:]
		if at := strings.LastIndex(r, "@"); at >= 0 {
			r = r[at+1:]
		}
	} else if at := strings.Index(r, "@"); at >= 0 {
		r = r[at+1:]
	}
	if i := strings.Index(r, ":"); i > 0 && !strings.Contains(r[:i], "/") {
		// scp-style SSH remote: host:owner/repo.
		r = r[:i] + "/" + r[i+1:]
	}
	r = strings.TrimSuffix(r, "/")
	r = strings.TrimSuffix(r, ".git")
	return strings.ToLower(r)
}

// RepoPath resolves remote for machine from the configured mapping. It tries the normalized
// remote, the original trimmed remote and a suffix match on host/path (useful when the setting
// uses a full URL and git.status reports host/path).
func RepoPath(paths RepoPaths, remote, machine string) (string, bool) {
	if len(paths) == 0 || strings.TrimSpace(machine) == "" {
		return "", false
	}
	want := NormalizeRemote(remote)
	keys := make([]string, 0, len(paths))
	for k := range paths {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		nk := NormalizeRemote(key)
		if want == "" || (nk != want && !strings.HasSuffix(nk, "/"+want) && !strings.HasSuffix(want, "/"+nk)) {
			continue
		}
		byMachine := paths[key]
		if p := strings.TrimSpace(byMachine[machine]); p != "" {
			return p, true
		}
	}
	return "", false
}

// RepoPathForMachines tries the target's canonical id, configured name and any other aliases in
// order, returning the first configured path.
func RepoPathForMachines(paths RepoPaths, remote string, machines ...string) (string, bool) {
	for _, machine := range machines {
		if p, ok := RepoPath(paths, remote, machine); ok {
			return p, true
		}
	}
	return "", false
}

// ResolveRepoCwd maps a workspace directory to another machine using the repository remote. The
// configured mapping wins; without one it returns false so the caller can try its normal home
// re-homing and finally report directory_missing.
func ResolveRepoCwd(paths RepoPaths, remote, machine string) (string, bool) {
	return RepoPath(paths, remote, machine)
}

// Start is one admitted task's startup reservation. StartedAt is the hub clock at admission and
// MemoryBytes is zero when the workload budget should be used.
type Start struct {
	machine     string
	workload    string
	startedAt   time.Time
	memoryBytes int64
}

// NewStart constructs a startup reservation.
func NewStart(machine, workload string, startedAt time.Time) Start {
	return Start{machine: machine, workload: workload, startedAt: startedAt}
}

// WithMemoryBytes overrides the workload's per-slot memory budget.
func (st Start) WithMemoryBytes(v int64) Start { st.memoryBytes = v; return st }

// ReservationBytes sums starts younger than the 120-second warm-up window. A zero or future
// start time is ignored; now is supplied by the caller to keep the rule deterministic.
func ReservationBytes(starts []Start, now time.Time) int64 {
	var total int64
	for _, st := range starts {
		if st.startedAt.IsZero() || st.startedAt.After(now) || now.Sub(st.startedAt) > ReservationWindow {
			continue
		}
		if st.memoryBytes > 0 {
			total += st.memoryBytes
		} else {
			total += BudgetFor(st.workload).memoryBytes
		}
	}
	return total
}

// Reservations is a concurrency-safe per-machine start ledger. It intentionally keeps starts for
// the warm-up window even if the claim is released: a process starting seconds later still needs
// headroom that the previous metrics sample cannot yet see.
type Reservations struct {
	mu     sync.Mutex
	starts map[string][]Start
}

// Note records one start. An empty machine is ignored.
func (r *Reservations) Note(machine, workload string, now time.Time) {
	if strings.TrimSpace(machine) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.starts == nil {
		r.starts = map[string][]Start{}
	}
	r.starts[machine] = append(r.starts[machine], NewStart(machine, workload, now))
}

// Memory returns the machine's unexpired reservation bytes and prunes expired entries.
func (r *Reservations) Memory(machine string, now time.Time) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.starts[machine][:0]
	for _, st := range r.starts[machine] {
		if !st.startedAt.IsZero() && !st.startedAt.After(now) && now.Sub(st.startedAt) <= ReservationWindow {
			kept = append(kept, st)
		}
	}
	if len(kept) == 0 {
		delete(r.starts, machine)
		return 0
	}
	r.starts[machine] = kept
	return ReservationBytes(kept, now)
}

// Reset clears all machines. It is intended for tests and for an explicit process-wide reset.
func (r *Reservations) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.starts = nil
}

// DefaultReservations is the process-wide ledger used by the assistant gate. Keeping it here
// avoids adding a Service field or another root-package file.
var DefaultReservations Reservations

// LoadHistory keeps the last few distinct metric samples per machine. Sample timestamps are
// supplied by the caller (the node's Unix seconds), so repeated reads of one snapshot do not
// refill the history with duplicates.
type LoadHistory struct {
	mu      sync.Mutex
	lastT   map[string]int64
	samples map[string][]float64
}

// Observe records load for machine when sampleT is newer than the last observed timestamp and
// returns the latest samples oldest first. Timestamps <= 0 (test fixtures, unknown samples) do
// not mutate history; the caller may still pass the current load directly.
func (h *LoadHistory) Observe(machine string, sampleT int64, load float64) []float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sampleT <= 0 || math.IsNaN(load) || math.IsInf(load, 0) || load < 0 {
		return append([]float64(nil), h.samples[machine]...)
	}
	if h.lastT == nil {
		h.lastT = map[string]int64{}
		h.samples = map[string][]float64{}
	}
	if sampleT != h.lastT[machine] {
		h.lastT[machine] = sampleT
		h.samples[machine] = append(h.samples[machine], load)
		if len(h.samples[machine]) > LoadSampleCount {
			h.samples[machine] = h.samples[machine][len(h.samples[machine])-LoadSampleCount:]
		}
	}
	return append([]float64(nil), h.samples[machine]...)
}

// Reset clears every machine's load history.
func (h *LoadHistory) Reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastT, h.samples = nil, nil
}
