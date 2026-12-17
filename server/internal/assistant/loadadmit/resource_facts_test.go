package loadadmit

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssembleResourceFacts(t *testing.T) {
	const memory = int64(16 << 30)
	metric := func(used int64) *proto.MetricSample {
		return &proto.MetricSample{MemTotal: memory, MemUsed: used}
	}
	swapMetric := func(used, total int64) *proto.MetricSample {
		sample := metric(memory / 2)
		sample.SwapUsed, sample.SwapTotal = used, total
		return sample
	}
	cases := []struct {
		name                string
		osName              string
		cores               int
		sample              *proto.MetricSample
		reason, os          string
		available           int64
		swapUsed, swapTotal int64
	}{
		{name: "valid linux", osName: "linux", cores: 8, sample: metric(memory / 2), os: "linux", available: memory / 2},
		{name: "swap used above total", osName: "linux", cores: 8, sample: swapMetric(11, 10), os: "linux", available: memory / 2},
		{name: "negative swap used", osName: "linux", cores: 8, sample: swapMetric(-1, 10), os: "linux", available: memory / 2},
		{name: "zero swap total", osName: "linux", cores: 8, sample: swapMetric(4, 0), os: "linux", available: memory / 2},
		{name: "valid swap reading", osName: "linux", cores: 8, sample: swapMetric(4, 10), os: "linux", available: memory / 2, swapUsed: 4, swapTotal: 10},
		{name: "negative memory used", osName: "linux", cores: 8, sample: metric(-1), reason: "memory_ambiguous"},
		{name: "memory used above total", osName: "linux", cores: 8, sample: metric(memory + 1), reason: "memory_ambiguous"},
		{name: "zero memory total", osName: "linux", cores: 8, sample: &proto.MetricSample{}, reason: "memory_ambiguous"},
		{name: "no cores", osName: "linux", cores: 0, sample: metric(1), reason: "no_cores"},
		{name: "uppercase darwin", osName: " Darwin ", cores: 8, sample: metric(1), os: "darwin", available: memory - 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts, reason := AssembleResourceFacts(tc.osName, tc.cores, tc.sample, nil, nil, "")
			if reason != tc.reason {
				t.Fatalf("reason = %q, want %q", reason, tc.reason)
			}
			if reason != "" {
				return
			}
			if facts.OS() != tc.os || facts.Available() != tc.available {
				t.Fatalf("facts os=%q available=%d, want %q %d", facts.OS(), facts.Available(), tc.os, tc.available)
			}
			if facts.SwapUsed() != tc.swapUsed || facts.SwapTotal() != tc.swapTotal {
				t.Fatalf("swap = %d/%d, want %d/%d", facts.SwapUsed(), facts.SwapTotal(), tc.swapUsed, tc.swapTotal)
			}
		})
	}
}
