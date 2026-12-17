package admissionline

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDynamicSlotsModeDefaultsAndValidation(t *testing.T) {
	if got := DynamicSlotsMode(assistantwire.AdmissionSettings{}); got != DynamicSlotsShadow {
		t.Fatalf("empty mode = %q, want shadow", got)
	}
	for _, mode := range []string{DynamicSlotsOff, DynamicSlotsShadow, DynamicSlotsOn} {
		cfg := assistantwire.AdmissionSettings{DynamicSlots: mode}
		if got := DynamicSlotsMode(cfg); got != mode {
			t.Errorf("mode %q resolved to %q", mode, got)
		}
		if err := ValidateSettings(cfg); err != nil {
			t.Errorf("valid mode %q rejected: %v", mode, err)
		}
	}
	if err := ValidateSettings(assistantwire.AdmissionSettings{DynamicSlots: "yes"}); err == nil {
		t.Fatal("unknown dynamic_slots accepted")
	}
	if err := ValidateSettings(assistantwire.AdmissionSettings{Spill: "sometimes"}); err == nil {
		t.Fatal("unknown spill accepted")
	}
	if err := ValidateSettings(assistantwire.AdmissionSettings{RepoPaths: map[string]map[string]string{
		"https://github.com/example/app": {"box": "/srv/app"},
	}}); err != nil {
		t.Fatalf("valid repo_paths rejected: %v", err)
	}
	if err := ValidateSettings(assistantwire.AdmissionSettings{RepoPaths: map[string]map[string]string{
		"https://github.com/example/app": {"box": " "},
	}}); err == nil {
		t.Fatal("empty repo path accepted")
	}
}

func TestSpillOnlyActiveWithEnforcement(t *testing.T) {
	cfg := assistantwire.AdmissionSettings{Spill: SpillOnRefusal}
	if got := SpillMode(cfg); got != SpillOff {
		t.Fatalf("spill in shadow = %q, want off", got)
	}
	cfg.DynamicSlots = DynamicSlotsOn
	if got := SpillMode(cfg); got != SpillOnRefusal {
		t.Fatalf("spill while on = %q, want on_refusal", got)
	}
	cfg.Spill = SpillProactive
	if got := SpillMode(cfg); got != SpillOff {
		t.Fatalf("unavailable proactive spill = %q, want off", got)
	}
	if err := ValidateSettings(cfg); err == nil {
		t.Fatal("proactive spill must be rejected until a later change wires it")
	}
}

func TestProcessCapAutoOnlyWhenDynamicOn(t *testing.T) {
	legacy := StaticLimits("linux", false, assistantwire.AdmissionSettings{})
	if legacy.MaxProcs() != DefaultMaxClaudeProcs {
		t.Fatalf("shadow/off default cap = %d, want legacy %d", legacy.MaxProcs(), DefaultMaxClaudeProcs)
	}
	on := StaticLimits("linux", false, assistantwire.AdmissionSettings{DynamicSlots: DynamicSlotsOn})
	if on.MaxProcs() != AutoMaxClaudeProcs {
		t.Fatalf("dynamic on cap = %d, want auto 0", on.MaxProcs())
	}
	explicit := 7
	withCap := StaticLimits("linux", false, assistantwire.AdmissionSettings{DynamicSlots: DynamicSlotsOn, MaxClaudeProcs: &explicit})
	if withCap.MaxProcs() != explicit {
		t.Fatalf("explicit cap = %d, want %d", withCap.MaxProcs(), explicit)
	}
	hub := StaticLimits("linux", true, assistantwire.AdmissionSettings{DynamicSlots: DynamicSlotsOn})
	if hub.MaxProcs() != AutoMaxClaudeProcs {
		t.Fatalf("hub dynamic cap = %d, want auto", hub.MaxProcs())
	}
	hubExplicit := 4
	hub = StaticLimits("linux", true, assistantwire.AdmissionSettings{DynamicSlots: DynamicSlotsOn, HubMaxClaudeProcs: &hubExplicit})
	if hub.MaxProcs() != hubExplicit {
		t.Fatalf("explicit hub cap = %d, want %d", hub.MaxProcs(), hubExplicit)
	}
}

func TestExplicitWindowAndMachineProcessCapsSurviveAuto(t *testing.T) {
	on := assistantwire.AdmissionSettings{DynamicSlots: DynamicSlotsOn}
	procs := 3
	window := &assistantwire.AdmissionWindow{Name: "night", Start: "00:00", End: "06:00", MaxClaudeProcs: &procs}
	lim := StaticLimits("linux", false, on).WithWindow(window)
	if lim.MaxProcs() != procs {
		t.Fatalf("window cap = %d, want %d", lim.MaxProcs(), procs)
	}
	on.Machines = map[string]assistantwire.MachineAdmission{"box": {MaxClaudeProcs: &procs}}
	eff := EffectiveLimits(on, "box", "linux", false, "", time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC), time.UTC)
	if eff.Limits().MaxProcs() != procs {
		t.Fatalf("machine cap = %d, want %d", eff.Limits().MaxProcs(), procs)
	}
}
