package relaypriority

import "testing"

func TestOwnerTurnPreemptAllowed(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		guardOn, active, authz bool
		want                   bool
	}{
		{"no active turn always allowed", false, false, false, true},
		{"legacy off blocks unauthorized", false, true, false, false},
		{"legacy off allows owner quote", false, true, true, true},
		{"guard on blocks even owner quote", true, true, true, false},
		{"guard on blocks unauthorized", true, true, false, false},
		{"guard on inactive turn allowed", true, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwnerTurnPreemptAllowed(tc.guardOn, tc.active, tc.authz); got != tc.want {
				t.Fatalf("OwnerTurnPreemptAllowed(%v,%v,%v)=%v want %v",
					tc.guardOn, tc.active, tc.authz, got, tc.want)
			}
		})
	}
}

func TestSuppressInterject(t *testing.T) {
	for _, tc := range []struct {
		name             string
		guardOn, active  bool
		interject, owner bool
		want             bool
	}{
		{"machine relay suppressed", true, true, true, false, true},
		{"owner card answer kept", true, true, true, true, false},
		{"guard off keeps interject", false, true, true, false, false},
		{"inactive turn keeps interject", true, false, true, false, false},
		{"no interject nothing to suppress", true, true, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SuppressInterject(tc.guardOn, tc.active, tc.interject, tc.owner); got != tc.want {
				t.Fatalf("SuppressInterject=%v want %v", got, tc.want)
			}
		})
	}
}

func TestRelayInterjectParam(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		interject, owner, tried bool
		guardOn, active         bool
		wantValue, wantSet      bool
	}{
		{"interject with guard off set true", true, false, false, false, true, true, true},
		{"suppressed relay gets explicit false under guard", true, false, false, true, true, false, true},
		{"ordinary relay under guard explicit false blocks legacy fallback", false, false, false, true, true, false, true},
		{"guard off leaves param unset for legacy fallback", false, false, false, false, true, false, false},
		{"inactive turn leaves param unset", false, false, false, true, false, false, false},
		{"owner answer keeps explicit interject", true, true, false, true, true, true, true},
		{"owner non-interject answer stays unset", false, true, false, true, true, false, false},
		{"interrupt already timed out pins false even guard off", true, false, true, false, true, false, true},
		{"interrupt already timed out beats owner flag", true, true, true, true, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, set := RelayInterjectParam(tc.interject, tc.owner, tc.guardOn, tc.active, tc.tried)
			if v != tc.wantValue || set != tc.wantSet {
				t.Fatalf("RelayInterjectParam()=(%v,%v) want (%v,%v)", v, set, tc.wantValue, tc.wantSet)
			}
		})
	}
}

func TestLegacyInterjectInjection(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		legacy, guard, active, callback bool
		wantValue, wantSet              bool
	}{
		{"legacy off guarded machine callback still pins false", false, true, true, true, false, true},
		{"legacy off owner send leaves unset", false, true, true, false, false, false},
		{"legacy on owner send keeps true", true, true, true, false, true, true},
		{"legacy on machine callback guarded active pins false", true, true, true, true, false, true},
		{"legacy on machine callback guard off keeps true", true, false, true, true, true, true},
		{"legacy on machine callback inactive turn keeps true", true, true, false, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, set := LegacyInterjectInjection(tc.legacy, tc.guard, tc.active, tc.callback)
			if v != tc.wantValue || set != tc.wantSet {
				t.Fatalf("LegacyInterjectInjection()=(%v,%v) want (%v,%v)", v, set, tc.wantValue, tc.wantSet)
			}
		})
	}
}

func TestApplyLegacyInterject(t *testing.T) {
	t.Run("machine callback guarded active pins false", func(t *testing.T) {
		p := map[string]any{"resume_only": true}
		ApplyLegacyInterject(p, true, true, true)
		if p["interject_background"] != false {
			t.Fatalf("params=%v want explicit false", p)
		}
	})
	t.Run("owner send legacy on stays true", func(t *testing.T) {
		p := map[string]any{}
		ApplyLegacyInterject(p, true, true, true)
		if p["interject_background"] != true {
			t.Fatalf("params=%v want true", p)
		}
	})
	t.Run("legacy off leaves key absent", func(t *testing.T) {
		p := map[string]any{"resume_only": true}
		ApplyLegacyInterject(p, false, false, false)
		if _, ok := p["interject_background"]; ok {
			t.Fatalf("params=%v want no key", p)
		}
	})
	t.Run("explicit key is never overwritten", func(t *testing.T) {
		p := map[string]any{"interject_background": true, "resume_only": true}
		ApplyLegacyInterject(p, true, true, true)
		if p["interject_background"] != true {
			t.Fatalf("explicit value changed: %v", p)
		}
	})
}

// R2-Q1: a scheduled resume callback may already carry interject_background=true
// stamped by sendModel from the legacy switch; the guard must overwrite it at
// the send boundary while an owner page tap (resume_only but no machine marker)
// keeps its explicit value.
func TestEnforceMachineCallbackInterject(t *testing.T) {
	t.Run("scheduled task with both switches on active turn pinned false", func(t *testing.T) {
		p := map[string]any{"resume_only": true, "task_execution": true, "interject_background": true}
		EnforceMachineCallbackInterject(p, true, true, true)
		if p["interject_background"] != false {
			t.Fatalf("got %v want false", p["interject_background"])
		}
	})
	t.Run("message_source callback overwritten", func(t *testing.T) {
		p := map[string]any{"resume_only": true, "message_source": &struct{}{}, "interject_background": true}
		EnforceMachineCallbackInterject(p, true, true, true)
		if p["interject_background"] != false {
			t.Fatalf("got %v want false", p["interject_background"])
		}
	})
	t.Run("guard off leaves legacy true", func(t *testing.T) {
		p := map[string]any{"resume_only": true, "task_execution": true, "interject_background": true}
		EnforceMachineCallbackInterject(p, true, false, true)
		if p["interject_background"] != true {
			t.Fatalf("got %v want true", p["interject_background"])
		}
	})
	t.Run("inactive turn leaves value", func(t *testing.T) {
		p := map[string]any{"resume_only": true, "task_execution": true, "interject_background": true}
		EnforceMachineCallbackInterject(p, true, true, false)
		if p["interject_background"] != true {
			t.Fatalf("got %v want true", p["interject_background"])
		}
	})
	t.Run("owner page tap resume_only without machine marker keeps explicit true", func(t *testing.T) {
		p := map[string]any{"resume_only": true, "interject_background": true}
		EnforceMachineCallbackInterject(p, true, true, true)
		if p["interject_background"] != true {
			t.Fatalf("owner tap must keep explicit true, got %v", p["interject_background"])
		}
	})
	t.Run("owner fresh send gets legacy default", func(t *testing.T) {
		p := map[string]any{}
		EnforceMachineCallbackInterject(p, true, true, true)
		if p["interject_background"] != true {
			t.Fatalf("owner send legacy default=%v want true", p["interject_background"])
		}
	})
}

func TestMachineResumeCallback(t *testing.T) {
	if !MachineResumeCallback(map[string]any{"resume_only": true, "task_execution": true}) {
		t.Fatal("task_execution should classify as machine callback")
	}
	if MachineResumeCallback(map[string]any{"resume_only": true}) {
		t.Fatal("bare resume_only (owner tap) is not a machine callback")
	}
}

func TestDigestSignalsInterruptAttempted(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"empty", "", false},
		{"invalid", "{not json", false},
		{"no marker", `[{"kind":"sigDecisionReply"}]`, false},
		{"marker false", `[{"interrupt_attempted":false}]`, false},
		{"marker true", `[{"interrupt_attempted":true}]`, true},
		{"one of several", `[{"interrupt_attempted":false},{"interrupt_attempted":true}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DigestSignalsInterruptAttempted(tc.raw); got != tc.want {
				t.Fatalf("DigestSignalsInterruptAttempted()=%v want %v", got, tc.want)
			}
		})
	}
}
