package planproposal_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/planproposal"
)

// What the plan keeps of a start (StoredLaunch): the task's own launcher, model, effort, speed and tier, never what
// the try resolved for it; what the try put in place of the resolved launch (a launcher the computer has for a default
// it lacks, what an engine ran instead) unless a policy decided it; the permission the try settled unless a policy's
// preset brought it; and the task's own ultracode and agy_mode where a policy filled them in. CallerPermission
// separately drives the next start.
func TestStoredLaunchIsTheTasksOwn(t *testing.T) {
	on := true
	boost, none := "boost", ""
	emptyPermission, explicitPermission := "", "acceptEdits"
	for _, c := range []struct {
		name       string
		ran        models.StartPick
		caller     *models.StartPick
		filled     models.StartFill
		named      models.StartNamed
		callerPerm *string
		want       models.StartPick
	}{
		{"read back before any try", models.StartPick{Launcher: "first", Model: "model-one", Tier: "deep"}, nil, models.StartFill{}, models.StartNamed{}, nil,
			models.StartPick{Launcher: "first", Model: "model-one", Tier: "deep"}},
		{"a tier or the default resolved it",
			models.StartPick{Launcher: "first", Model: "model-one", Effort: "high", Speed: "fast", Tier: "deep", Permission: "bypassPermissions"},
			&models.StartPick{Tier: "deep", Permission: "default"}, models.StartFill{}, models.StartNamed{}, nil,
			models.StartPick{Tier: "deep", Permission: "bypassPermissions"}},
		{"generated permission stays settled with empty caller provenance", models.StartPick{Permission: "bypassPermissions"},
			&models.StartPick{}, models.StartFill{}, models.StartNamed{}, &emptyPermission, models.StartPick{Permission: "bypassPermissions"}},
		{"explicit caller provenance does not replace the settled mode", models.StartPick{Permission: "bypassPermissions"},
			&models.StartPick{Permission: "acceptEdits"}, models.StartFill{}, models.StartNamed{}, &explicitPermission,
			models.StartPick{Permission: "bypassPermissions"}},
		{"policy preset keeps the current settled permission", models.StartPick{Permission: "acceptEdits"},
			&models.StartPick{}, models.StartFill{Preset: true}, models.StartNamed{}, &emptyPermission,
			models.StartPick{Permission: "acceptEdits"}},
		{"policy preset keeps an explicit caller's own permission", models.StartPick{Permission: "bypassPermissions"},
			&models.StartPick{Permission: "acceptEdits"}, models.StartFill{Preset: true}, models.StartNamed{}, &explicitPermission,
			models.StartPick{Permission: "acceptEdits"}},
		{"the computer lacked the default", models.StartPick{Launcher: "claude", Effort: "low"},
			&models.StartPick{Model: "model-three", Effort: "low"}, models.StartFill{}, models.StartNamed{Launcher: true, NoModel: true}, nil,
			models.StartPick{Launcher: "claude", Effort: "low"}},
		{"an engine stood in with the model it offers", models.StartPick{Launcher: "second", Model: "model-one", Effort: "high"},
			&models.StartPick{Tier: "deep"}, models.StartFill{}, models.StartNamed{Launcher: true}, nil,
			models.StartPick{Launcher: "second"}},
		{"an engine ran its own default model", models.StartPick{Launcher: "first", Effort: "high"},
			&models.StartPick{Model: "model-three"}, models.StartFill{}, models.StartNamed{NoModel: true}, nil,
			models.StartPick{}},
		{"an engine ran another effort", models.StartPick{Launcher: "first", Model: "model-one", Effort: "low"},
			&models.StartPick{Effort: "high"}, models.StartFill{}, models.StartNamed{Effort: true}, nil,
			models.StartPick{Effort: "low"}},
		{"an engine lowered the policy's effort", models.StartPick{Launcher: "first", Effort: "low"},
			&models.StartPick{}, models.StartFill{Effort: true}, models.StartNamed{Effort: true}, nil,
			models.StartPick{}},
		{"an engine replaced a policy preset's launcher", models.StartPick{Launcher: "second", Model: "model-four", Permission: "bypassPermissions"},
			&models.StartPick{Permission: "acceptEdits"}, models.StartFill{Preset: true}, models.StartNamed{Launcher: true}, nil,
			models.StartPick{Permission: "acceptEdits"}},
		{"a policy's ultracode", models.StartPick{Launcher: "first", Ultracode: &on}, &models.StartPick{}, models.StartFill{Ultracode: true}, models.StartNamed{}, nil,
			models.StartPick{}},
		{"a policy's agy_mode", models.StartPick{Launcher: "agy", AgyMode: &boost}, &models.StartPick{}, models.StartFill{AgyMode: true}, models.StartNamed{}, nil,
			models.StartPick{}},
		{"a caller's explicit agy_mode opt-out", models.StartPick{Launcher: "agy", AgyMode: &none},
			&models.StartPick{AgyMode: &none}, models.StartFill{}, models.StartNamed{}, nil,
			models.StartPick{AgyMode: &none}},
		{"a caller's own agy_mode", models.StartPick{Launcher: "agy", AgyMode: &boost},
			&models.StartPick{AgyMode: &boost}, models.StartFill{}, models.StartNamed{}, nil,
			models.StartPick{AgyMode: &boost}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := planproposal.StoredLaunch(c.ran, c.caller, c.filled.Preset, c.filled.Effort, c.filled.Ultracode, c.filled.AgyMode, c.named, c.callerPerm)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("stored %+v, want %+v", got, c.want)
			}
		})
	}
}
