package procinfo

import (
	"os"
	"runtime"
	"testing"
	"time"
)

func TestStartTimeOfOwnProcess(t *testing.T) {
	started, ok := StartTime(os.Getpid())
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if ok {
			t.Fatalf("StartTime on %s = %v, want unknown", runtime.GOOS, started)
		}
		return
	}
	if !ok || started.After(time.Now()) || time.Since(started) > 24*time.Hour {
		t.Fatalf("StartTime(self) = %v, %v", started, ok)
	}
	if _, ok := StartTime(0); ok {
		t.Fatal("pid 0 has a start time")
	}
}

func TestLinuxStartTimeAvoidsInt64Overflow(t *testing.T) {
	boot := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)

	if _, ok := linuxStartTime(boot, -1); ok {
		t.Fatalf("negative ticks should fail")
	}

	for _, tc := range []struct {
		name  string
		ticks int64
		want  time.Time
	}{
		{
			name:  "zero_ticks",
			ticks: 0,
			want:  boot,
		},
		{
			name:  "fractional_seconds",
			ticks: 12345, // 123.45s
			want:  boot.Add(123*time.Second + 450*time.Millisecond),
		},
		{
			// Exceeds math.MaxInt64 / time.Second (9,223,372,036), which previously overflowed int64 nanoseconds.
			name:  "over_1067_days_uptime",
			ticks: 10_000_000_057, // 100,000,000.57s (~1,157.4 days)
			want:  time.Unix(boot.Unix()+100_000_000, 570_000_000).UTC(),
		},
		{
			name:  "ten_years_uptime",
			ticks: 31_536_000_099, // 315,360,000.99s
			want:  time.Unix(boot.Unix()+315_360_000, 990_000_000).UTC(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := linuxStartTime(boot, tc.ticks)
			if !ok {
				t.Fatalf("linuxStartTime(%d) returned ok=false", tc.ticks)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("linuxStartTime(%d) = %v, want %v", tc.ticks, got, tc.want)
			}
		})
	}
}
