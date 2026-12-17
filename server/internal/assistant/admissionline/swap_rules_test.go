package admissionline

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const swapGiB = int64(1 << 30)

func TestSwapRuleCases(t *testing.T) {
	cases := []struct {
		name, osName      string
		total, memUsed    int64
		swapUsed, swapCap int64
		want              string
	}{
		{"linux denies at 96% with 3GiB free", "linux", 16 * swapGiB, 13 * swapGiB, 58 * swapGiB / 10, 6 * swapGiB, "assistant-tasks.admission_swap"},
		{"below the line", "linux", 16 * swapGiB, 13 * swapGiB, 4 * swapGiB, 6 * swapGiB, ""},
		{"just below the line", "linux", 16 * swapGiB, 13 * swapGiB, 79 * swapGiB / 100, swapGiB, ""},
		{"stale swap with memory free", "linux", 16 * swapGiB, 6 * swapGiB, 6 * swapGiB, 6 * swapGiB, ""},
		{"a quarter free is enough", "linux", 16 * swapGiB, 12 * swapGiB, 6 * swapGiB, 6 * swapGiB, ""},
		{"no swap configured", "linux", 16 * swapGiB, 13 * swapGiB, 0, 0, ""},
		{"no swap reading", "linux", 16 * swapGiB, 13 * swapGiB, 5 * swapGiB, 0, ""},
		{"out of range reading", "linux", 16 * swapGiB, 13 * swapGiB, 7 * swapGiB, 6 * swapGiB, ""},
		{"negative reading", "linux", 16 * swapGiB, 13 * swapGiB, -1, 6 * swapGiB, ""},
		{"unused swap", "linux", 16 * swapGiB, 13 * swapGiB, 0, 6 * swapGiB, ""},
		{"36GiB normal dynamic swapfile", "darwin", 36 * swapGiB, 295 * swapGiB / 10, 6 * swapGiB, 7 * swapGiB, ""},
		{"36GiB after swapfile shrink", "darwin", 36 * swapGiB, 28 * swapGiB, 35 * swapGiB / 10, 4 * swapGiB, ""},
		{"36GiB moderate swap", "darwin", 36 * swapGiB, 30 * swapGiB, 9 * swapGiB, 10 * swapGiB, ""},
		{"16GiB normal swap", "darwin", 16 * swapGiB, 13 * swapGiB, 24 * swapGiB / 10, 3 * swapGiB, ""},
		{"16GiB just below 32% RAM", "darwin", 16 * swapGiB, 13 * swapGiB, 5 * swapGiB, 6 * swapGiB, ""},
		{"64GiB normal swap", "darwin", 64 * swapGiB, 52 * swapGiB, 8 * swapGiB, 9 * swapGiB, ""},
		{"uppercase Darwin", "Darwin", 36 * swapGiB, 295 * swapGiB / 10, 6 * swapGiB, 7 * swapGiB, ""},
		{"quarter RAM free", "darwin", 16 * swapGiB, 12 * swapGiB, 6 * swapGiB, 6 * swapGiB, ""},
		{"no swapfiles", "darwin", 16 * swapGiB, 13 * swapGiB, 0, 0, ""},
		{"allocated but unused", "darwin", 16 * swapGiB, 13 * swapGiB, 0, swapGiB, ""},
		{"darwin out of range", "darwin", 16 * swapGiB, 13 * swapGiB, 7 * swapGiB, 6 * swapGiB, ""},
		{"darwin negative", "darwin", 16 * swapGiB, 13 * swapGiB, -1, 6 * swapGiB, ""},
		{"16GiB swapping hard", "darwin", 16 * swapGiB, 13 * swapGiB, 58 * swapGiB / 10, 6 * swapGiB, "assistant-tasks.admission_swap_memory"},
		{"exact 32% RAM boundary", "darwin", 25 * swapGiB, 21 * swapGiB, 8 * swapGiB, 9 * swapGiB, "assistant-tasks.admission_swap_memory"},
		{"36GiB heavy despite swapfile headroom", "darwin", 36 * swapGiB, 30 * swapGiB, 12 * swapGiB, 16 * swapGiB, "assistant-tasks.admission_swap_memory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key, _ := Swap(tc.osName, tc.total-tc.memUsed, tc.total, tc.swapUsed, tc.swapCap, DefaultMaxSwapPercent)
			if key != tc.want {
				t.Fatalf("Swap(%s, total=%d used=%d) key = %q, want %q", tc.osName, tc.total, tc.memUsed, key, tc.want)
			}
		})
	}
}

func TestDirectionCapPureResolution(t *testing.T) {
	cfg := assistantwire.AdmissionSettings{
		DirectionCapByDirection: map[string]int{"dir-1": 2, "Infra": 3},
		DirectionCapByProject:   map[string]int{"persona": 8},
	}
	if got := DirectionCap(cfg, "dir-1", "", "persona"); got != 2 {
		t.Fatalf("id override = %d, want 2", got)
	}
	if got := DirectionCap(cfg, "dir-4", "Infra", ""); got != 3 {
		t.Fatalf("name override = %d, want 3", got)
	}
	if got := DirectionCap(cfg, "dir-2", "", "persona"); got != 8 {
		t.Fatalf("project fallback = %d, want 8", got)
	}
	if got := DirectionCap(cfg, "dir-3", "", "other"); got != 0 {
		t.Fatalf("unset cap = %d, want 0", got)
	}
	for _, cap := range []int{8, 99} {
		if got := DirectionCap(assistantwire.AdmissionSettings{DirectionCap: &cap}, "dir-5", "", ""); got != cap {
			t.Fatalf("global cap %d = %d", cap, got)
		}
	}
	zero := 0
	if got := DirectionCap(assistantwire.AdmissionSettings{DirectionCap: &zero}, "dir-6", "", ""); got != 0 {
		t.Fatalf("explicit zero cap = %d, want unlimited", got)
	}
}

func TestDirectionLineClearTable(t *testing.T) {
	for _, tc := range []struct {
		inFlight, limit int
		want            bool
	}{{0, 0, false}, {1, 0, false}, {0, -1, false}, {7, -1, false}, {0, 1, true}, {7, 8, true}, {1, 1, false}, {8, 8, false}, {9, 8, false}} {
		if got := DirectionLineClear(tc.inFlight, tc.limit); got != tc.want {
			t.Fatalf("DirectionLineClear(%d,%d) = %v, want %v", tc.inFlight, tc.limit, got, tc.want)
		}
	}
}
