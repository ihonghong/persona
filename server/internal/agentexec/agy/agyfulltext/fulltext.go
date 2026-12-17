package agytext

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	truncation     = lazyre.New(`\n<truncated (\d+) bytes>\n`)
	tailTruncation = lazyre.New(`\n<truncated (\d+) bytes>$`)
)

// HasTruncation reports an inline truncation marker.
func HasTruncation(text string) bool { return truncation.MatchString(text) }

// HasTailTruncation reports a trailing truncation marker.
func HasTailTruncation(text string) bool { return tailTruncation.MatchString(text) }

// MatchingFullText says the full text matches every omitted byte count from the preview's markers.
func MatchingFullText(preview, full string) bool {
	for _, m := range truncation.FindAllStringSubmatchIndex(preview, -1) {
		omitted, err := strconv.Atoi(preview[m[2]:m[3]])
		prefix, suffix := preview[:m[0]], preview[m[1]:]
		if err == nil && omitted > 0 && len(full)-len(prefix)-len(suffix) == omitted &&
			strings.HasPrefix(full, prefix) && strings.HasSuffix(full, suffix) {
			return true
		}
	}
	return false
}

// MatchingTailTruncation is MatchingFullText for a tail truncation marker.
func MatchingTailTruncation(preview, full string) bool {
	m := tailTruncation.FindStringSubmatchIndex(preview)
	if m == nil {
		return false
	}
	omitted, err := strconv.Atoi(preview[m[2]:m[3]])
	prefix := preview[:m[0]]
	return err == nil && omitted > 0 && len(full)-len(prefix) == omitted && strings.HasPrefix(full, prefix)
}

// MarshalArg encodes an argument value compactly without HTML escaping.
func MarshalArg(v any) (string, bool) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", false
	}
	return strings.TrimSuffix(buf.String(), "\n"), true
}

// DecodeToolArgs decodes a JSON object argument map, keeping each value as its
// raw JSON token so nested numbers and key order survive comparison.
func DecodeToolArgs(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var args map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(raw), &args) != nil || args == nil {
		return nil, false
	}
	return args, true
}

// canonicalArg re-encodes one JSON value the way encoding/json's default
// Marshal does (HTML escaping on, numbers preserved), matching the legacy
// decode-into-any then marshal pipeline.
func canonicalArg(raw json.RawMessage) (json.RawMessage, bool) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return out, true
}

const maxArgMatchDepth = 64

func matchesStringOrTruncation(compactStr, target string) bool {
	return compactStr == target || MatchingFullText(compactStr, target) || MatchingTailTruncation(compactStr, target)
}

func compactRawJSON(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return "", false
	}
	return buf.String(), true
}

func decodeSingleJSON(s string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, false
	}
	return val, true
}

// MatchingFullArg says a compact argument value matches its full-export value,
// including through a truncation marker or a fuller JSON encoding. Both sides are
// raw JSON tokens; a compact side that is a JSON string may carry the serialized
// form of the value.
func MatchingFullArg(compactVal, fullVal json.RawMessage) bool {
	return matchingFullArg(compactVal, fullVal, true, 0)
}

func matchingFullArg(compactRaw, fullRaw json.RawMessage, allowStringJSON bool, depth int) bool {
	if depth > maxArgMatchDepth {
		return false
	}
	compactRaw = bytes.TrimSpace(compactRaw)
	fullRaw = bytes.TrimSpace(fullRaw)
	if len(compactRaw) == 0 {
		return false
	}
	switch compactRaw[0] {
	case '"':
		var cv string
		if json.Unmarshal(compactRaw, &cv) != nil {
			return false
		}
		if len(fullRaw) > 0 && fullRaw[0] == '"' {
			var fullStr string
			if json.Unmarshal(fullRaw, &fullStr) == nil && matchesStringOrTruncation(cv, fullStr) {
				return true
			}
		}
		if !allowStringJSON {
			return false
		}
		if compactJSON, ok := compactRawJSON(fullRaw); ok && matchesStringOrTruncation(cv, compactJSON) {
			return true
		}
		if rawTrimmed := strings.TrimSpace(string(fullRaw)); rawTrimmed != "" && matchesStringOrTruncation(cv, rawTrimmed) {
			return true
		}
		if fullJSON, ok := canonicalArg(fullRaw); ok {
			if matchesStringOrTruncation(cv, string(fullJSON)) {
				return true
			}
		}
		if decoded, ok := decodeSingleJSON(cv); ok {
			if decodedJSON, err := json.Marshal(decoded); err == nil {
				if fullJSON, ok := canonicalArg(fullRaw); ok && bytes.Equal(decodedJSON, fullJSON) {
					return true
				}
			}
			if inner, ok := compactRawJSON(json.RawMessage(mustMarshalAny(decoded))); ok && (inner[0] == '{' || inner[0] == '[') {
				if matchingFullArg(json.RawMessage(inner), fullRaw, false, depth+1) {
					return true
				}
			}
		}
		return false
	case '[':
		var cSlice []json.RawMessage
		if json.Unmarshal(compactRaw, &cSlice) != nil {
			return false
		}
		var fSlice []json.RawMessage
		if json.Unmarshal(fullRaw, &fSlice) != nil || len(cSlice) != len(fSlice) {
			return false
		}
		for i := range cSlice {
			if !matchingFullArg(cSlice[i], fSlice[i], false, depth+1) {
				return false
			}
		}
		return true
	case '{':
		var cMap map[string]json.RawMessage
		if json.Unmarshal(compactRaw, &cMap) != nil {
			return false
		}
		var fMap map[string]json.RawMessage
		if json.Unmarshal(fullRaw, &fMap) != nil || len(cMap) != len(fMap) {
			return false
		}
		for k, cv := range cMap {
			fv, ok := fMap[k]
			if !ok || !matchingFullArg(cv, fv, false, depth+1) {
				return false
			}
		}
		return true
	}
	compactJSON, ok1 := canonicalArg(compactRaw)
	fullJSON, ok2 := canonicalArg(fullRaw)
	return ok1 && ok2 && bytes.Equal(compactJSON, fullJSON)
}

// mustMarshalAny re-encodes a decoded generic value for a structural retry.
func mustMarshalAny(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// ReadAt reads [start, end) of f in one bounded allocation.
func ReadAt(f *os.File, start, end int64) ([]byte, error) {
	size := end - start
	if size < 0 || int64(int(size)) != size {
		return nil, errors.New("invalid Antigravity export size")
	}
	raw := make([]byte, int(size))
	_, err := f.ReadAt(raw, start)
	return raw, err
}

// ToolCall is a tool call's name and arguments for full-text comparison.
type ToolCall struct {
	name string
	args json.RawMessage
}

// NewToolCall builds a ToolCall.
func NewToolCall(name string, args json.RawMessage) ToolCall {
	return ToolCall{name: name, args: append(json.RawMessage(nil), args...)}
}

// MatchingFullToolCalls says each compact call matches its full-export call.
func MatchingFullToolCalls(compact, full []ToolCall) bool {
	if len(compact) == 0 || len(compact) != len(full) {
		return false
	}
	for i := range compact {
		c, f := compact[i], full[i]
		if c.name != f.name {
			return false
		}
		cArgs, cOK := DecodeToolArgs(c.args)
		fArgs, fOK := DecodeToolArgs(f.args)
		if !cOK || !fOK {
			if !bytes.Equal(bytes.TrimSpace(c.args), bytes.TrimSpace(f.args)) {
				return false
			}
			continue
		}
		if len(cArgs) != len(fArgs) {
			return false
		}
		for k, cv := range cArgs {
			fv, ok := fArgs[k]
			if !ok || !matchingFullArg(cv, fv, true, 0) {
				return false
			}
		}
	}
	return true
}

// ArgPreview splits a clipped argument at the exporter's trailing or inline
// truncation marker. A zero omitted count means no valid marker.
func ArgPreview(value string) (head, tail string, omitted int) {
	match := tailTruncation.FindStringSubmatchIndex(value)
	if match == nil {
		match = truncation.FindStringSubmatchIndex(value)
	}
	if match != nil {
		if n, err := strconv.Atoi(value[match[2]:match[3]]); err == nil && n > 0 {
			return value[:match[0]], value[match[1]:], n
		}
	}
	return value, "", 0
}
