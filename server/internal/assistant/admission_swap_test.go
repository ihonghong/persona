//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// swapSample is a healthy 8-core reading (light load, two working sessions) with memUsed of 16 GiB in use and the swap
// figures given, so only the swap line can refuse it.
func swapSample(d *resourceDevs, memUsed, swapUsed, swapTotal int64) {
	d.machines["busy"] = admissionMachine(8)
	s := admissionSample(1.0, 16*gib, memUsed, 2)
	s.SwapUsed, s.SwapTotal = swapUsed, swapTotal
	d.samples["busy"] = s
}

// pinAdmission replaces the cached assistant.admission setting with raw, written as the owner would write it.
func pinAdmission(t *testing.T, s *Service, raw string) {
	t.Helper()
	var cfg AdmissionSettings
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	s.admission.cached, s.admission.at = &cfg, time.Now()
}

func swapRefusal(s *Service, percent int, used, total, available int64) string {
	return admissionText(s, "admission_swap", i18n.Args{"percent": percent, "used": humanBytes(used),
		"total": humanBytes(total), "available": humanBytes(available)})
}

func TestAdmissionSwapSetting(t *testing.T) {
	for _, c := range []struct {
		name, setting string
		swapUsed      int64 // of 10 GiB
		refused       bool
	}{
		{"default refuses at 80%", `{}`, 8 * gib, true},
		{"default allows 70%", `{}`, 7 * gib, false},
		{"raised for every computer", `{"max_swap_percent":95}`, 9 * gib, false},
		{"lowered for every computer", `{"max_swap_percent":50}`, 6 * gib, true},
		{"per computer wins", `{"max_swap_percent":95,"machines":{"busy":{"max_swap_percent":50}}}`, 6 * gib, true},
		{"per computer raised", `{"machines":{"busy":{"max_swap_percent":100}}}`, 9 * gib, false},
		{"another computer's entry does not apply", `{"machines":{"idle":{"max_swap_percent":99}}}`, 9 * gib, true},
		{"above 100 keeps the default", `{"max_swap_percent":150}`, 8 * gib, true},
		{"zero keeps the default", `{"max_swap_percent":0}`, 8 * gib, true},
		{"negative keeps the default", `{"machines":{"busy":{"max_swap_percent":-5}}}`, 8 * gib, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, d := admissionHub(t)
			healthyIdle(d)
			pinAdmission(t, s, c.setting)
			swapSample(d, 13*gib, c.swapUsed, 10*gib)
			_, err := s.admitTaskStart(context.Background(), admissionPlanTask("busy", machineFixed))
			if c.refused != (err != nil) {
				t.Fatalf("refused=%v, want %v (err %v)", err != nil, c.refused, err)
			}
			if err != nil && !strings.Contains(err.Error(), admissionText(s, "admission_swap", i18n.Args{
				"percent": int(c.swapUsed * 100 / (10 * gib)), "used": humanBytes(c.swapUsed),
				"total": humanBytes(10 * gib), "available": humanBytes(3 * gib)})) {
				t.Fatalf("want a swap refusal, got %v", err)
			}
		})
	}
}

func swapMemoryRefusal(s *Service, used, memTotal, available int64, maxSwap float64) string {
	limit := int64(math.Round(float64(memTotal) * admissionDarwinSwapBudgetNum * maxSwap / (100 * admissionDarwinSwapBudgetDen)))
	return admissionText(s, "admission_swap_memory", i18n.Args{
		"used":      humanBytes(used),
		"percent":   int(used * 100 / memTotal),
		"memory":    humanBytes(memTotal),
		"limit":     humanBytes(limit),
		"available": humanBytes(available),
	})
}

func TestAdmissionSwapLinuxFixedUnchanged(t *testing.T) {
	s, f, d := admissionHub(t)
	healthyIdle(d)
	swapSampleOS(d, "linux", 36*gib, 295*gib/10, 6*gib, 7*gib)
	ctx := context.Background()
	_, err := s.admitTaskStart(ctx, admissionPlanTask("busy", machineFixed))
	if want := swapRefusal(s, 85, 6*gib, 7*gib, 65*gib/10); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if starts := taskStartMachines(f); len(starts) != 0 {
		t.Fatalf("a refused start reached a node: %v", starts)
	}
	swapSampleOS(d, "linux", 36*gib, 295*gib/10, 55*gib/10, 7*gib)
	if _, err := s.admitTaskStart(ctx, admissionPlanTask("busy", machineFixed)); err != nil {
		t.Fatalf("Linux node below 80%% fixed swap was refused: %v", err)
	}
}

func TestAdmissionSwapDarwinSetting(t *testing.T) {
	for _, c := range []struct {
		name, setting      string
		memTotal, swapUsed int64
		maxSwap            float64
		refused            bool
	}{
		{"default refuses 5.8 GiB on 16 GiB Mac", `{"min_memory_bytes":2147483648}`, 16 * gib, 58 * gib / 10, 80, true},
		{"default allows 5.0 GiB on 16 GiB Mac", `{"min_memory_bytes":2147483648}`, 16 * gib, 5 * gib, 80, false},
		{"raised globally allows 5.8 GiB on 16 GiB Mac", `{"min_memory_bytes":2147483648,"max_swap_percent":95}`, 16 * gib, 58 * gib / 10, 95, false},
		{"lowered globally refuses 7.5 GiB on 36 GiB Mac", `{"max_swap_percent":50}`, 36 * gib, 75 * gib / 10, 50, true},
		{"lowered globally allows 6.0 GiB on 36 GiB Mac", `{"max_swap_percent":50}`, 36 * gib, 6 * gib, 50, false},
		{"per machine tighter beats global", `{"min_memory_bytes":2147483648,"max_swap_percent":95,"machines":{"busy":{"max_swap_percent":50}}}`, 16 * gib, 35 * gib / 10, 50, true},
		{"per machine looser beats global", `{"min_memory_bytes":2147483648,"max_swap_percent":50,"machines":{"busy":{"max_swap_percent":95}}}`, 16 * gib, 58 * gib / 10, 95, false},
		{"another machine entry ignored", `{"min_memory_bytes":2147483648,"machines":{"idle":{"max_swap_percent":95}}}`, 16 * gib, 58 * gib / 10, 80, true},
		{"above 100 keeps default", `{"min_memory_bytes":2147483648,"max_swap_percent":150}`, 16 * gib, 58 * gib / 10, 80, true},
		{"zero keeps default", `{"min_memory_bytes":2147483648,"max_swap_percent":0}`, 16 * gib, 58 * gib / 10, 80, true},
		{"negative keeps default", `{"min_memory_bytes":2147483648,"machines":{"busy":{"max_swap_percent":-5}}}`, 16 * gib, 58 * gib / 10, 80, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, d := admissionHub(t)
			healthyIdle(d)
			pinAdmission(t, s, c.setting)
			free := 3 * gib
			if c.memTotal >= 36*gib {
				free = 6 * gib
			}
			swapSampleOS(d, "darwin", c.memTotal, c.memTotal-free, c.swapUsed, c.swapUsed+gib)
			_, err := s.admitTaskStart(context.Background(), admissionPlanTask("busy", machineFixed))
			if c.refused != (err != nil) || (err != nil && !strings.Contains(err.Error(), swapMemoryRefusal(s, c.swapUsed, c.memTotal, free, c.maxSwap))) {
				t.Fatalf("refused=%v want=%v err=%v", err != nil, c.refused, err)
			}
		})
	}
}

func TestAdmissionDarwinLoadAndMemoryDefaults(t *testing.T) {
	ctx := context.Background()
	s, _, d := admissionHub(t)
	setOS := func(id, osName string) { d.machines[id] = admissionMachine(8); d.machines[id].System.OS = osName }
	check := func(wantSub string) {
		t.Helper()
		_, err := s.admitTaskStart(ctx, admissionPlanTask("busy", machineFixed))
		if (wantSub == "") != (err == nil) || wantSub != "" && !strings.Contains(err.Error(), wantSub) {
			t.Fatalf("err = %v, want %q", err, wantSub)
		}
	}
	setOS("busy", "darwin")
	d.samples["busy"] = admissionSample(80.0, 16*gib, 12*gib, 1)
	check("")
	d.machines["busy"] = admissionMachine(8)
	d.machines["busy"].OS = "darwin"
	check("")
	for _, osName := range []string{"linux", ""} {
		setOS("busy", osName)
		check("80.0")
	}
	setOS("busy", "darwin")
	setOS("idle", "darwin")
	d.samples["busy"], d.samples["idle"] = admissionSample(80.0, 16*gib, 8*gib, 1), admissionSample(2.0, 16*gib, 8*gib, 1)
	if got, ok := s.recommendMachine(ctx, "", nil); !ok || got.ID != "idle" {
		t.Fatalf("darwin load tie-breaker = %+v (%v), want idle", got, ok)
	}
	d.samples["busy"] = admissionSample(1.0, 16*gib, 125*gib/10, 1) // 3.5 GiB free
	check("4.0 GiB")
	pinAdmission(t, s, `{"machines":{"busy":{"min_memory_bytes":2147483648}}}`)
	check("")
	pinAdmission(t, s, `{}`)
	for _, osName := range []string{"linux", "windows", ""} {
		setOS("busy", osName)
		check("")
	}
	setOS("busy", "darwin")
	d.samples["busy"] = nil
	check(admissionText(s, "admission_no_metrics", nil))
}
