package ownercard

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
)

const MaxDisplay = 12000

func ownerActionDisplay(item ActionItem) (string, error) {
	if len(item.Canonical) > MaxDisplay {
		return "", errors.New("owner-action item is too large to display in full; use its ordinary approval card")
	}
	// RedactArgs is the existing channel privacy boundary. Secret values still
	// participate in the fingerprint, so changing one requires fresh approval,
	// but they are not copied into a chat card.
	redacted := proto.RedactArgs(json.RawMessage(item.Canonical))
	if redacted == "" {
		return "", errors.New("owner-action input cannot be displayed")
	}
	var out bytes.Buffer
	if err := json.Indent(&out, []byte(redacted), "", "  "); err != nil {
		return "", err
	}
	if out.Len() > MaxDisplay {
		return "", errors.New("owner-action item is too large to display in full; use its ordinary approval card")
	}
	return out.String(), nil
}

func ItemDisplay(item ActionItem) (string, error) {
	arguments, err := ownerActionDisplay(item)
	if err != nil {
		return "", err
	}
	if item.Display == "" {
		return arguments, nil
	}
	text := item.Display + "\n\nCanonical arguments:\n" + arguments
	if len(text) > MaxDisplay {
		return "", errors.New("built-in before/after and canonical arguments are too large to display in full")
	}
	return text, nil
}
