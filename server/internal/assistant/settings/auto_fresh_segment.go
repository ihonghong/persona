package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ErrAutoFreshSegmentPatch refuses a malformed automatic chat section settings update.
var ErrAutoFreshSegmentPatch = errors.New("invalid automatic chat section settings")

// DecodeAutoFreshSegmentPatch reads and validates one automatic chat section settings patch.
func DecodeAutoFreshSegmentPatch(raw json.RawMessage) (assistantwire.AutoFreshSegmentPatch, error) {
	var p assistantwire.AutoFreshSegmentPatch
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("%w: %v", ErrAutoFreshSegmentPatch, err)
	}
	if p == (assistantwire.AutoFreshSegmentPatch{}) {
		return p, ErrAutoFreshSegmentPatch
	}
	return p, nil
}

// FreshSegmentValues projects a resolved section rotation policy to the client view.
func FreshSegmentValues(p segmentrotate.Policy) assistantwire.AutoFreshSegmentValues {
	return assistantwire.AutoFreshSegmentValues{
		Enabled: p.Enabled(), IdleMinutes: p.IdleMinutes(), MinCompactions: p.MinCompactions(),
		MaxItems: p.MaxItems(), MaxTokens: p.MaxTokens(),
	}
}
