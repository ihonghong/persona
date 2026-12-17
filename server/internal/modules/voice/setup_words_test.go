package voice

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Every code the extension may report has words in each language: the extension host shows them
// (internal/extmgr/voice_extension.go, hub-voice_extension.setup_* and warn_*).
func TestVoiceSetupWords(t *testing.T) {
	for _, l := range i18n.Langs {
		for _, key := range []string{"setup_" + SetupURLAndKey, "setup_" + SetupKey, "setup_" + SetupURL,
			"setup_" + SetupPipelineSTT, "setup_" + SetupPipelineTTS, "setup_" + SetupPipelineSTTAndTTS,
			"warn_" + WarnFormIDTaken, "warn_" + WarnFormNoKey, "warn_" + WarnDefaultUnknown,
			"warn_" + WarnSTTURL, "warn_" + WarnSTTModel, "warn_" + WarnSTTFormat, "warn_" + WarnPipelineNoSTT, "warn_" + WarnPipelineNoTTS,
			"warn_" + WarnTTSURL, "warn_" + WarnTTSModel, "warn_" + WarnTTSFormat, "warn_" + WarnTTSDefaultVoice, "warn_" + WarnTTSSampleRate,
			"warn_" + WarnChatHeaders, "warn_" + WarnChatExtra,
			"warn_" + WarnAvatarURL, "warn_" + WarnAvatarDialect, "warn_" + WarnAvatarID, "warn_" + WarnAvatarRoom,
			"warn_" + WarnAvatarKeys, "warn_" + WarnAvatarVideo} {
			if k := "hub-voice_extension." + key; i18n.T(l, k) == k {
				t.Errorf("%s: no %s", l, k)
			}
		}
	}
}
