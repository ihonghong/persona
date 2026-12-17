package loadadmit

import (
	"math"
	"testing"
	"time"
)

func ptr64(v int64) *int64 { return &v }

func baseInput(workload string) Input {
	return Input{
		osName: "linux", cores: 100, available: 1 << 40, totalMemory: 1 << 40,
		memoryFloor: -1, workload: workload,
	}
}

func TestBudgetForworkloads(t *testing.T) {
	cases := map[string]Budget{
		"light":    {memoryBytes: GiB, cpuCores: 0.5},
		"standard": {memoryBytes: 5 * GiB / 2, cpuCores: 1},
		"heavy":    {memoryBytes: 6 * GiB, cpuCores: 2},
		"":         {memoryBytes: 5 * GiB / 2, cpuCores: 1},
		"unknown":  {memoryBytes: 5 * GiB / 2, cpuCores: 1},
	}
	for name, want := range cases {
		got := BudgetFor(name)
		if got.MemoryBytes() != want.memoryBytes || got.CPUCores() != want.cpuCores {
			t.Errorf("%q budget = %+v, want %+v", name, got, want)
		}
	}
}

func TestSlotsMemoryCPUDiskBottlenecks(t *testing.T) {
	for _, workload := range []string{WorkloadLight, WorkloadStandard, WorkloadHeavy} {
		budget := BudgetFor(workload)
		t.Run(workload+"/memory", func(t *testing.T) {
			in := baseInput(workload)
			in.available = 3*budget.MemoryBytes() + GiB/2
			in.totalMemory = in.available
			got := Evaluate(in)
			if got.memorySlots != 3 || got.total != 3 || got.limitedBy != "memory" {
				t.Fatalf("memory result = %+v, want 3 memory-limited slots", got)
			}
		})
		t.Run(workload+"/cpu", func(t *testing.T) {
			in := baseInput(workload)
			in.cores, in.load1 = 8, ptr64Float(1)
			want := int(math.Floor(7 / budget.CPUCores()))
			got := Evaluate(in)
			if got.cpuSlots != want || got.total != want || got.limitedBy != "cpu" {
				t.Fatalf("cpu result = %+v, want %d cpu-limited slots", got, want)
			}
		})
		t.Run(workload+"/disk", func(t *testing.T) {
			in := baseInput(workload)
			in.diskFree = ptr64(35 * GiB)
			got := Evaluate(in)
			if got.diskSlots != 3 || got.total != 3 || got.limitedBy != "disk" {
				t.Fatalf("disk result = %+v, want 3 disk-limited slots", got)
			}
		})
	}
}

func ptr64Float(v float64) *float64 { return &v }

func TestMemoryFloorAndInFlightReservations(t *testing.T) {
	const available = int64(20 * GiB)
	floor := int64(2 * GiB)
	per := MemoryStandardBytes
	if got := MemorySlots(available, floor, 0, per); got != 7 {
		t.Fatalf("without reservations = %d, want 7", got)
	}
	if got := MemorySlots(available, floor, 5*GiB, per); got != 5 {
		t.Fatalf("with 5GiB reserved = %d, want 5", got)
	}
	if got := MemorySlots(available, floor, 100*GiB, per); got != 0 {
		t.Fatalf("over-reserved = %d, want 0", got)
	}
	in := baseInput(WorkloadStandard)
	in.available = available
	in.totalMemory = available
	in.memoryFloor = floor
	in.inFlightMemory = 5 * GiB
	if got := Slots(in); got != 5 {
		t.Fatalf("Slots with floor/reservation = %d, want 5", got)
	}
	in.reservedMemory = 5 * GiB // alias must not double count
	if got := Slots(in); got != 5 {
		t.Fatalf("aliased reservation double counted: %d", got)
	}
}

func TestReservationWindowAndLedger(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	starts := []Start{
		NewStart("a", WorkloadLight, now),
		NewStart("a", WorkloadStandard, now.Add(-119*time.Second)),
		NewStart("a", WorkloadHeavy, now.Add(-ReservationWindow)),
		NewStart("a", WorkloadHeavy, now.Add(-ReservationWindow-time.Second)),
		NewStart("a", WorkloadHeavy, now.Add(time.Second)),
	}
	want := MemoryLightBytes + MemoryStandardBytes + MemoryHeavyBytes
	if got := ReservationBytes(starts, now); got != want {
		t.Fatalf("ReservationBytes = %d, want %d", got, want)
	}
	var r Reservations
	r.Note("a", WorkloadStandard, now)
	r.Note("b", WorkloadHeavy, now)
	if got := r.Memory("a", now); got != MemoryStandardBytes {
		t.Fatalf("ledger a = %d, want %d", got, MemoryStandardBytes)
	}
	if got := r.Memory("a", now.Add(ReservationWindow+time.Second)); got != 0 {
		t.Fatalf("expired ledger a = %d, want 0", got)
	}
	r.Reset()
}

func TestSwapPressureFactor(t *testing.T) {
	const total = 64 * GiB
	if got := SwapPressureFactor("linux", total/2, total, 0, 1, 65, 80); got != 1 {
		t.Fatalf("healthy available memory factor = %v, want 1", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 50, 80); got != 1 {
		t.Fatalf("50%% swap factor = %v, want 1", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 65, 80); math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("65%% swap factor = %v, want 0.5", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 80, 80); got != 0 {
		t.Fatalf("80%% swap factor = %v, want 0", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 95, 80); got != 0 {
		t.Fatalf("95%% swap factor = %v, want 0", got)
	}
	// macosName compares used swap against 40% of RAM: 8GiB of 40GiB is 50% effective.
	if got := SwapPressureFactor("darwin", 1*GiB, 40*GiB, 8*GiB, 0, 0, 80); got != 1 {
		t.Fatalf("darwin effective 50%% factor = %v, want 1", got)
	}
}

func TestSwapFactorScalesFinalSlotCount(t *testing.T) {
	in := baseInput(WorkloadStandard)
	in.available = 40 * GiB    // (40-0)/2.5 = 16 memory slots
	in.totalMemory = 256 * GiB // available is under total/4, so swap pressure applies
	in.swapUsedPercent = 65    // factor 0.5
	in.maxSwapPercent = 80
	in.cores = 100
	got := Evaluate(in)
	if got.memorySlots != 16 || got.swapFactor != 0.5 || got.total != 8 {
		t.Fatalf("scaled result = %+v, want 16*0.5=8", got)
	}
}

func TestMacosNameSoftTargetLoadAndSmoothing(t *testing.T) {
	linux := baseInput(WorkloadStandard)
	linux.cores, linux.load1 = 8, ptr64Float(1)
	darwin := linux
	darwin.osName = "darwin"
	if got := Slots(linux); got != 7 {
		t.Fatalf("linux slots = %d, want 7", got)
	}
	if got := Slots(darwin); got != 11 {
		t.Fatalf("darwin slots = %d, want 11", got)
	}
	if got := SmoothLoad([]float64{1, 2, 3}); math.Abs(got-2.25) > 1e-9 {
		t.Fatalf("SmoothLoad(1,2,3) = %v, want 2.25", got)
	}
	if got := SmoothLoad([]float64{9, 9, 9, 1, 2, 3}); math.Abs(got-2.25) > 1e-9 {
		t.Fatalf("SmoothLoad must use the last three samples, got %v", got)
	}
	if got := SmoothLoad([]float64{math.NaN(), -1, 4}); got != 4 {
		t.Fatalf("SmoothLoad ignored invalid samples = %v, want 4", got)
	}
	darwin.load1 = nil
	darwin.loadSamples = []float64{1, 2, 3} // smoothed 2.25 -> 1.5*8-2.25=9.75 -> 9
	if got := Slots(darwin); got != 9 {
		t.Fatalf("smoothed darwin slots = %d, want 9", got)
	}
}

func TestDispatchLimitBoundsAndBasis(t *testing.T) {
	cases := []struct {
		configured, free int
		want             int
		basis            string
	}{
		{3, 0, 3, BasisConfigured},
		{3, 6, 3, BasisConfigured},
		{3, 10, 5, BasisFleetHeadroom},
		{3, 100, 12, BasisFleetHeadroom},
		{5, 4, 5, BasisConfigured},
		{0, 30, 12, BasisFleetHeadroom},
		{20, 100, 20, BasisConfigured}, // an explicit higher configured floor is never lowered
	}
	for _, tc := range cases {
		got, basis := DispatchLimit(tc.configured, tc.free)
		if got != tc.want || basis != tc.basis {
			t.Errorf("DispatchLimit(%d,%d) = %d,%s want %d,%s", tc.configured, tc.free, got, basis, tc.want, tc.basis)
		}
	}
}

func TestSpillMovabilityAndPolicies(t *testing.T) {
	if Movable("fixed", false) {
		t.Fatal("explicit fixed must not move")
	}
	if !Movable("", false) || !Movable("flexible", false) {
		t.Fatal("unset/flexible policy should be movable")
	}
	if Movable("flexible", true) {
		t.Fatal("a machine-local workspace must not move")
	}
	if ShouldSpill(SpillOff, true, 0, 5, true) {
		t.Fatal("off must not spill")
	}
	if !ShouldSpill(SpillOnRefusal, true, 0, 3, true) {
		t.Fatal("on_refusal must spill after refusal")
	}
	if ShouldSpill(SpillOnRefusal, false, 3, 8, true) {
		t.Fatal("on_refusal must not spill a task the target can take")
	}
	if !ShouldSpill(SpillProactive, false, 3, 5, true) {
		t.Fatal("proactive gap of two should move")
	}
	if ShouldSpill(SpillProactive, false, 3, 4, true) {
		t.Fatal("proactive gap below two should stay")
	}
	if ShouldSpill(SpillProactive, true, 0, 5, false) {
		t.Fatal("immovable task must never spill")
	}
}

func TestRepoPathMapping(t *testing.T) {
	paths := RepoPaths{
		"https://github.com/example/app.git": {
			"gpu-box": "/srv/repos/app",
			"mac":     "/Users/me/src/app",
		},
	}
	for _, remote := range []string{
		"https://github.com/example/app.git",
		"git@" + "github.com:example/app.git",
		"github.com/example/app",
	} {
		got, ok := RepoPath(paths, remote, "gpu-box")
		if !ok || got != "/srv/repos/app" {
			t.Errorf("RepoPath(%q) = %q,%v", remote, got, ok)
		}
	}
	if _, ok := RepoPath(paths, "https://github.com/example/other.git", "gpu-box"); ok {
		t.Fatal("unmapped repository matched")
	}
	if _, ok := RepoPath(paths, "https://github.com/example/app.git", "other-box"); ok {
		t.Fatal("unmapped machine matched")
	}
}
