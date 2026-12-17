//go:build !persona_without_deepseek_speech && !persona_core_only

package all

import (
	deepseekspeech "github.com/nwverse/persona/server/extensions/deepseek-speech"
	"github.com/nwverse/persona/server/internal/builtinext"
)

func init() {
	builtinext.RegisterStandard(builtinext.StandardExtension{
		Module: deepseekspeech.ExtensionID, Subcommand: deepseekspeech.ExtensionID, Summary: "Run the DeepSeek speech extension",
		Manifest: deepseekspeech.Manifest, Locales: deepseekspeech.Locales, Run: deepseekspeech.Run,
	})
}
