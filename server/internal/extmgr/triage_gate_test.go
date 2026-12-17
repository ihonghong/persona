package extmgr

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
)

// A plugin whose inbox needs the assistant's sorting is let on by the model that sorts each item, single-item sorting
// (inbox.triage.item), not by Sorting's own: the two differ once the owner gives single-item sorting a model of its
// own.
func TestPluginGateAsksSingleItemSorting(t *testing.T) {
	rec := extension.Record{ID: "sample-mail", Enabled: true, Source: extension.SourceDev}
	m := &extension.Manifest{ID: "sample-mail", Name: "Sample Mail", Runtime: &extension.Runtime{Mode: extension.RuntimeDeno},
		Contributes: map[string]json.RawMessage{
			"connectors": json.RawMessage(`[{"id":"mail","name":"Mail","capabilities":["status","inbox"]}]`)}}
	for _, tc := range []struct {
		name          string
		sorting, item bool
	}{
		{"Sorting unset, single items on a model of their own", false, true},
		{"Sorting set, single items on a model that can't be called", true, false},
	} {
		var asked []string
		h := &Manager{opts: Options{Assistant: func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
			if method != assistantwire.MethodModelsUsable {
				return json.RawMessage(`{}`), nil
			}
			var p assistantwire.ModelsUsableParams
			_ = json.Unmarshal(params, &p)
			asked = append(asked, p.Purpose)
			usable := map[string]bool{"inbox.triage": tc.sorting, assistantwire.PurposeInboxTriageItem: tc.item}[p.Purpose]
			return json.Marshal(assistantwire.ModelsUsableResult{Usable: usable})
		}}}
		err := h.canEnableExtension(t.Context(), rec, m)
		if (err == nil) != tc.item || !slices.Equal(asked, []string{assistantwire.PurposeInboxTriageItem}) {
			t.Errorf("%s: switching on answered %v after asking about %v", tc.name, err, asked)
		}
	}
}
