package knowledge

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// WriteProjectReview writes full provenance for kb_get and explicit list requests.
func WriteProjectReview(b *strings.Builder, lang i18n.Lang, mode string, freshness *kbwire.ProjectFreshness, sources []kbwire.ProjectSource) {
	if mode == "" && freshness == nil && len(sources) == 0 {
		return
	}
	if freshness != nil && freshness.NeedsReview {
		b.WriteString(i18n.T(lang, "assistant-kb_tools.needs_review"))
		b.WriteByte(' ')
	}
	raw, _ := json.Marshal(struct {
		Mode      string                   `json:"project_mode,omitempty"`
		Freshness *kbwire.ProjectFreshness `json:"freshness,omitempty"`
		Sources   []kbwire.ProjectSource   `json:"sources,omitempty"`
	}{mode, freshness, sources})
	b.Write(raw)
}
