//go:build !persona_without_deepseek_speech && !persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func init() { wantStandards = append(wantStandards, "deepseek-speech") }

func TestDeepSeekSpeechStandardRegistration(t *testing.T) {
	count := 0
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if program.Module != "deepseek-speech" {
			continue
		}
		count++
		manifest, err := extension.Parse(program.Manifest)
		if err != nil || manifest.ID != program.Module || program.Subcommand != manifest.ID || program.Run == nil ||
			program.EnabledByDefault || program.DisableBuiltinHandoff || len(program.Locales) != 3 ||
			manifest.Permissions.FullHub() || len(manifest.Permissions.Hub) != 0 {
			t.Fatalf("invalid standard deepseek-speech program: %v", err)
		}
	}
	if count != 1 {
		t.Fatalf("got %d standard deepseek-speech producers", count)
	}
	for _, module := range Builtin() {
		if module.Info().ID == "deepseek-speech" {
			t.Fatal("deepseek-speech should not be registered in the legacy module kernel")
		}
	}
}
