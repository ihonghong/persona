package agyinput

import (
	"bytes"
	"encoding/json"
	"strings"

	agytext "github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ToolInput normalizes an Antigravity tool call name and arguments the same way as the companion projection.
var toolNames = map[string]string{
	"exit_plan_mode": "ExitPlanMode",
	"run_command":    "Bash", "view_file": "Read", "read_file": "Read", "write_to_file": "Write", "write_file": "Write",
	"replace_file_content": "Edit", "multi_replace_file_content": "MultiEdit", "edit_file": "Edit", "notebook_edit": "NotebookEdit",
	"grep_search": "Grep", "find_by_name": "Glob",
	"search_web": "WebSearch", "read_url_content": "WebFetch", "ask_question": "AskUserQuestion", "invoke_subagent": "Agent",
	"bash": "Bash", "read": "Read", "write": "Write", "edit": "Edit", "multi_edit": "MultiEdit", "ls": "LS", "grep": "Grep", "glob": "Glob",
	"web_fetch": "WebFetch", "web_search": "WebSearch", "todo_write": "TodoWrite",
}

// agyDecodeArgString decodes one JSON string, closing a clipped prefix after
// dropping any escape the exporter cut in half.
func decodeArgString(value string, clipped bool) (string, bool) {
	if !strings.HasPrefix(value, `"`) {
		return "", false
	}
	if clipped {
		if slash := strings.LastIndexByte(value, '\\'); slash >= 0 {
			escape := value[slash+1:]
			if escape == "" || strings.HasPrefix(escape, "u") && len(escape) < 5 {
				start := slash
				for start > 0 && value[start-1] == '\\' {
					start--
				}
				if (slash-start)%2 == 0 {
					value = value[:slash]
				}
			}
		}
		value += `"`
	}
	var decoded string
	err := json.Unmarshal([]byte(value), &decoded)
	return decoded, err == nil
}

func marshalString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func isNullToken(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// isEmptyValue reports an absent, null or empty JSON string value.
func isEmptyValue(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return true
	}
	if s, ok := stringToken(trimmed); ok {
		return s == ""
	}
	return false
}

func hasNonNull(args map[string]json.RawMessage, key string) bool {
	v, ok := args[key]
	return ok && !isNullToken(v)
}

// stringToken reports whether raw is a JSON string and returns its decoded value.
func stringToken(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(trimmed, &s) != nil {
		return "", false
	}
	return s, true
}

// canonicalRaw re-encodes a value with encoding/json's default escaping and
// number preservation, matching the legacy decode-into-any then marshal path.
func canonicalRaw(raw json.RawMessage) (json.RawMessage, bool) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return raw, false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw, false
	}
	return out, true
}

// normalizeValue copies a normalized JSON value so a failed decode leaves the
// original call available. Older exports can contain literal quotes in plain arguments.
func normalizeValue(raw json.RawMessage, truncated, encoded bool) (json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, false
	}
	switch raw[0] {
	case '"':
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return nil, false
		}
		head, tail, omitted := v, "", 0
		if truncated {
			head, tail, omitted = agytext.ArgPreview(v)
		}
		if encoded {
			if decoded, ok := decodeArgString(head, omitted > 0); ok {
				if omitted > 0 {
					decoded += transcript.ApproximateClipNote(len(decoded) + omitted + len(tail))
				}
				return marshalString(decoded), true
			}
			// Compact exports also JSON-encode non-string values (e.g. "1", "true", "null", "[...]").
			if omitted == 0 {
				var value any
				if err := json.Unmarshal([]byte(head), &value); err == nil {
					if encodedOut, err := json.Marshal(value); err == nil {
						return encodedOut, true
					}
				}
			}
			return nil, false
		}
		if omitted > 0 {
			return marshalString(head + transcript.ClipNote(len(head)+omitted+len(tail))), true
		}
		return marshalString(v), true
	case '[':
		var elems []json.RawMessage
		if json.Unmarshal(raw, &elems) != nil {
			return nil, false
		}
		out := make([]json.RawMessage, len(elems))
		for i, elem := range elems {
			normalized, ok := normalizeValue(elem, truncated, encoded)
			if !ok {
				return nil, false
			}
			out[i] = normalized
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, false
		}
		return b, true
	case '{':
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return nil, false
		}
		return normalizeArgs(fields, truncated, encoded)
	default:
		// Numbers, booleans and null keep their exact token.
		return append(json.RawMessage(nil), raw...), true
	}
}

func normalizeArgs(args map[string]json.RawMessage, truncated, encoded bool) (json.RawMessage, bool) {
	out := make(map[string]json.RawMessage, len(args))
	for k, elem := range args {
		normalized, ok := normalizeValue(elem, truncated, encoded)
		if !ok {
			return nil, false
		}
		out[k] = normalized
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, false
	}
	return b, true
}

// normalizeArgMap applies normalizeValue to every field and returns the map.
func normalizeArgMap(args map[string]json.RawMessage, truncated, encoded bool) (map[string]json.RawMessage, bool) {
	out := make(map[string]json.RawMessage, len(args))
	for k, elem := range args {
		normalized, ok := normalizeValue(elem, truncated, encoded)
		if !ok {
			return nil, false
		}
		out[k] = normalized
	}
	return out, true
}

func hasNonNilKey(m map[string]json.RawMessage, keys ...string) bool {
	for _, k := range keys {
		if v, ok := m[k]; ok && !isNullToken(v) {
			return true
		}
	}
	return false
}

// firstStringFieldRaw returns the decoded string when the key holds a JSON string token.
func firstStringFieldRaw(m map[string]json.RawMessage, keys ...string) (string, bool) {
	for _, k := range keys {
		if s, ok := stringToken(m[k]); ok {
			return s, true
		}
	}
	return "", false
}

// normalizeMultiEdits decodes an edits array, unwrapping compact-export JSON
// string layers up to three times, and projects each entry to canonical
// old_string/new_string raw JSON objects.
func normalizeMultiEdits(raw json.RawMessage) ([]json.RawMessage, bool) {
	v := bytes.TrimSpace(raw)
	for i := 0; i < 3; i++ {
		if len(v) == 0 || v[0] != '"' {
			break
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return nil, false
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return nil, false
		}
		v = json.RawMessage(trimmed)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(v, &items); err != nil {
		return nil, false
	}
	out := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(item, &m); err != nil {
			return nil, false
		}
		oldStr, hasOld := firstStringFieldRaw(m, "TargetContent", "Target", "old_string")
		newStr, hasNew := firstStringFieldRaw(m, "ReplacementContent", "Replacement", "new_string")
		if !hasOld && !hasNew {
			return nil, false
		}
		entry, err := json.Marshal(struct {
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		}{OldString: oldStr, NewString: newStr})
		if err != nil {
			return nil, false
		}
		out = append(out, entry)
	}
	return out, true
}

func normalizeMultiEditArgs(args map[string]json.RawMessage) {
	for _, key := range []string{"edits", "Edits", "ReplacementChunks"} {
		v, ok := args[key]
		if !ok || isNullToken(v) {
			continue
		}
		if edits, ok := normalizeMultiEdits(v); ok {
			encoded, err := json.Marshal(edits)
			if err != nil {
				return
			}
			delete(args, "ReplacementChunks")
			delete(args, "Edits")
			args["edits"] = encoded
		}
		return
	}
}

func ToolInput(name string, raw json.RawMessage, truncated bool) (string, json.RawMessage) {
	if name == "" {
		name = "tool"
	}
	base := strings.TrimPrefix(strings.TrimSpace(name), "default_api:")
	appName := toolNames[base]
	if appName == "" {
		appName = name
	}
	if raw = bytes.TrimSpace(raw); len(raw) > 0 && raw[0] == '[' {
		// Kept as an array, as the companion does; one too long to send is bounded like any other input, under "args".
		wrapped := append(append([]byte(`{"args":`), raw...), '}')
		if clipped := transcript.ClipToolInput(wrapped); len(clipped) < len(wrapped) {
			return appName, clipped
		}
		return appName, raw
	}
	args, ok := agytext.DecodeToolArgs(raw)
	if !ok {
		return appName, json.RawMessage("{}")
	}
	// The compact export wraps every string argument in a JSON string literal.
	// Decode only when the whole call fits that format.
	if decoded, ok := normalizeArgMap(args, truncated, true); ok {
		args = decoded
	} else if truncated {
		if preview, ok := normalizeArgMap(args, true, false); ok {
			args = preview
		}
	}
	if mappedName, mappedArgs, ok := agyplan.MapTool(name, args); ok {
		return mappedName, transcript.ClipToolInput(mappedArgs)
	}
	// Keep the arguments outside the alias mapping, including the model-authored toolSummary.
	// The canonical keys and legacy description keep their existing precedence for older clients.
	take := func(keys ...string) json.RawMessage {
		var value json.RawMessage
		for _, key := range keys {
			if len(value) == 0 || isNullToken(value) {
				if v, ok := args[key]; ok && !isNullToken(v) {
					value = v
				}
			}
			delete(args, key)
		}
		if len(value) == 0 || isNullToken(value) {
			return marshalString("")
		}
		return value
	}
	switch base {
	case "run_command":
		args["command"] = take("CommandLine", "command")
		legacyDescription := args["Cwd"]
		if hasNonNull(args, "Cwd") || hasNonNull(args, "cwd") {
			args["cwd"] = take("Cwd", "cwd")
		}
		if summary, ok := args["toolSummary"]; ok && !isNullToken(summary) {
			args["description"] = summary
		} else if len(legacyDescription) > 0 && !isNullToken(legacyDescription) {
			args["description"] = legacyDescription
		} else if _, ok := args["description"]; !ok {
			args["description"] = marshalString("")
		}
	case "view_file", "read_file":
		args["file_path"] = take("AbsolutePath", "Path", "file_path")
	case "write_to_file", "write_file":
		args["file_path"] = take("TargetFile", "Path", "file_path")
		args["content"] = take("CodeContent", "Content", "content")
	case "replace_file_content", "edit_file":
		args["file_path"] = take("TargetFile", "Path", "file_path")
		if base == "edit_file" &&
			!hasNonNilKey(args, "TargetContent", "Target", "old_string", "ReplacementContent", "Replacement", "new_string") &&
			hasNonNilKey(args, "Edits", "edits") {
			for _, k := range []string{"TargetContent", "Target", "old_string", "ReplacementContent", "Replacement", "new_string"} {
				delete(args, k)
			}
			appName = "MultiEdit"
			normalizeMultiEditArgs(args)
		} else {
			args["old_string"] = take("TargetContent", "Target", "old_string")
			args["new_string"] = take("ReplacementContent", "Replacement", "new_string")
		}
	case "multi_replace_file_content":
		args["file_path"] = take("TargetFile", "Path", "file_path")
		normalizeMultiEditArgs(args)
	case "notebook_edit":
		args["notebook_path"] = take("notebook_path", "NotebookPath", "TargetFile", "Path", "file_path")
	case "grep_search":
		args["pattern"] = take("Query", "Pattern", "pattern")
		args["path"] = take("SearchPath", "Path", "path")
	case "find_by_name":
		args["pattern"] = take("Pattern", "pattern")
		args["path"] = take("SearchDirectory", "Path", "path")
	case "search_web":
		args["query"] = take("query", "Query")
	case "read_url_content":
		args["url"] = take("Url", "url")
	case "invoke_subagent":
		description := args["toolSummary"]
		for _, key := range []string{"description", "Role", "TypeName"} {
			if isEmptyValue(description) {
				if v, ok := args[key]; ok {
					description = v
				}
			}
		}
		if isEmptyValue(description) {
			description = marshalString("subagent")
		}
		// An absent Subagents field renders as an empty prompt. The companion JSON-encodes its empty fallback.
		prompt := take("Subagents", "Prompt", "prompt")
		if _, ok := stringToken(prompt); !ok {
			if canonical, ok := canonicalRaw(prompt); ok {
				prompt = marshalString(string(canonical))
			}
		}
		args["description"], args["prompt"] = description, prompt
	}
	canonical := make(map[string]json.RawMessage, len(args))
	for k, v := range args {
		if c, ok := canonicalRaw(v); ok {
			canonical[k] = c
		} else {
			canonical[k] = v
		}
	}
	encoded, _ := json.Marshal(canonical)
	return appName, transcript.ClipToolInput(encoded)
}
