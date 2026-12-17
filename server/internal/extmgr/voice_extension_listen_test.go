package extmgr

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Hybrid listening's allowlist (#33626) holds at most 16 models, as the extension keeps, and its title and description
// are translated.
func TestVoiceManifestListenModels(t *testing.T) {
	v := needsVoiceModule(t)
	h := newTestManager(t)
	h.version = "1.2.3"
	raw, _ := json.Marshal(voiceManifest(h, v, "voice", ""))
	parsed, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := extension.ParseSchema(parsed.Configuration)
	if err != nil {
		t.Fatal(err)
	}
	models := func(n int) json.RawMessage {
		list := make([]string, n)
		for i := range list {
			list[i] = fmt.Sprintf("m%d", i)
		}
		b, _ := json.Marshal(map[string]any{"avatar_listen": true, "avatar_listen_models": list})
		return b
	}
	if err := schema.Check(models(16)); err != nil {
		t.Errorf("16 models: %v", err)
	}
	if err := schema.Check(models(17)); err == nil {
		t.Error("17 models taken: the extension keeps 16")
	}
	ts := voiceTranslations()
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		found := false
		for _, f := range ts.Schema(l, schema).Fields {
			if f.Name == "avatar_listen_models" {
				found = f.Title == i18n.T(l, "hub-voice_extension.manifest_avatar_listen_models_title") &&
					f.Description == i18n.T(l, "hub-voice_extension.manifest_avatar_listen_models_description") && f.Description != ""
			}
		}
		if !found {
			t.Errorf("%s: avatar_listen_models has no translated title and description", l)
		}
	}
}
