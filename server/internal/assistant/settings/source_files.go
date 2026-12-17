package settings

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// SourceFiles keeps the last readable manager.json and any pending one-time
// handover. The bus serializes merges with connection changes.
type SourceFiles struct {
	own        ownconfig.Config
	legacy     json.RawMessage
	legacySaid bool
}

func NewSourceFiles(initial ownconfig.Config) SourceFiles { return SourceFiles{own: initial} }

// Merge reads hand edits on every hello, including manager.updated. Capture
// provenance while both layers are available, even if their values coincide.
func (f *SourceFiles) Merge(h assistantwire.Hello, file string, limit int, logf func(string, ...any)) (assistantwire.Hello, DomainInputs) {
	if len(h.LegacyConfig) > 0 && file != "" {
		f.legacy, f.legacySaid = h.LegacyConfig, false
	}
	h.LegacyConfig = nil
	if f.legacy != nil {
		if err := takeLegacy(f.legacy, file, logf); err != nil {
			if !f.legacySaid {
				logf("configuration: could not take the hub's sections over into %s: %v (gone by as they came until they are)", file, err)
				f.legacySaid = true
			}
			var legacy ownconfig.Config
			if json.Unmarshal(f.legacy, &legacy) == nil {
				h = legacy.Over(h)
			}
		} else {
			f.legacy = nil
		}
	}
	own, err := ownconfig.Read(file, limit)
	if err != nil {
		logf("assistant: %s: %v (the sections it last read are kept until it is fixed)", file, err)
		own = f.own
	}
	merged := own.Over(h)
	inputs := domainInputs(merged, own)
	f.own = own
	return merged, inputs
}

func takeLegacy(legacy json.RawMessage, file string, logf func(string, ...any)) error {
	rep, err := managerconf.MoveFrom(legacy, file)
	if err != nil {
		return err
	}
	if len(rep.Moved) > 0 {
		logf("configuration: took %s over from the hub's hub.json into %s (once; as the hub had them: %s)",
			strings.Join(rep.Moved, ", "), file, rep.Backup)
	}
	if len(rep.Ignored) > 0 {
		logf("configuration: %s: the hub's hub.json has another value than %s, which is the one read (once)",
			strings.Join(rep.Ignored, ", "), file)
	}
	return nil
}
