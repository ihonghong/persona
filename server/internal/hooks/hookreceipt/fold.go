package hookreceipt

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
)

// Fold only results with a durable source. PostToolUse can replace the
// current result, not messages that the runtime has already submitted.
// Keep every other output field, including errors and provider metadata.
func foldResult(in hookwire.Input, ref handle, out any) any {
	r, ok := out.(result)
	if out != nil && !ok {
		return out
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(in.ToolResponse, &fields) != nil {
		return out
	}
	var body map[string]json.RawMessage
	var text string
	switch in.ToolName {
	case "Read":
		var input struct {
			Limit int `json:"limit"`
		}
		if json.Unmarshal(in.ToolInput, &input) != nil || input.Limit > 0 && input.Limit <= 100 {
			return out
		}
		var kind, path string
		if json.Unmarshal(fields["type"], &kind) != nil || kind != "text" || json.Unmarshal(fields["file"], &body) != nil ||
			json.Unmarshal(body["filePath"], &path) != nil || path != ref.Path || ref.Offset == 0 || json.Unmarshal(body["content"], &text) != nil {
			return out
		}
	case "Bash":
		// Without a runtime-owned persisted output, replacing stdout could
		// destroy the only copy. Never spool a second copy of shell output.
		var image, interrupted bool
		if json.Unmarshal(fields["isImage"], &image) != nil || image || json.Unmarshal(fields["interrupted"], &interrupted) != nil || interrupted ||
			json.Unmarshal(fields["stdout"], &text) != nil {
			return out
		}
	default:
		return out
	}
	if len(text) < 8<<10 {
		return out
	}
	summary := struct {
		Source  handle `json:"source"`
		Preview string `json:"preview"`
		Read    string `json:"reread"`
	}{ref, strings.ToValidUTF8(text[:256], ""), "Read(path, offset, limit=100)"}
	raw, _ := json.Marshal(summary)
	replacement, _ := json.Marshal(string(raw))
	if body != nil {
		body["content"] = replacement
		fields["file"], _ = json.Marshal(body)
	} else {
		fields["stdout"] = replacement
	}
	updated, err := json.Marshal(fields)
	if err != nil || len(updated) >= len(in.ToolResponse) || len(updated) > 4096 {
		return out
	}
	r.Output.Event = in.HookEventName
	r.Output.Updated = updated
	return r
}
