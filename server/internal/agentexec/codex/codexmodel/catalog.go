package codexmodel

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// CatalogMinVersion is the first Codex that reads a provider catalog without a
// feature switch.
var CatalogMinVersion = [3]int{0, 161, 0}

// CatalogFields are the fields every Codex model entry has, with the JSON kind
// of each ('"' string, 'b' boolean, 'i' whole number, '[' list, '{' object).
var CatalogFields = map[string]byte{
	"display_name": '"', "supported_reasoning_levels": '[', "shell_type": '"',
	"visibility": '"', "supported_in_api": 'b', "priority": 'i', "support_verbosity": 'b',
	"truncation_policy": '{', "experimental_supported_tools": '[',
}

// JSONKind returns raw's JSON kind as CatalogFields writes it; 0 for null, empty
// or anything else.
func JSONKind(raw json.RawMessage) byte {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0:
		return 0
	case raw[0] == '"', raw[0] == '[', raw[0] == '{':
		return raw[0]
	case raw[0] == 't', raw[0] == 'f':
		return 'b'
	case raw[0] == '-', raw[0] >= '0' && raw[0] <= '9':
		if bytes.ContainsAny(raw, ".eE") { // Codex's numbers here are integers: 1.0 or 1e3 fails its decoding
			return 0
		}
		return 'i'
	}
	return 0
}

// FieldsOfKinds returns obj's fields when it is a JSON object containing each of
// fields of its kind; nil otherwise.
func FieldsOfKinds(obj json.RawMessage, fields map[string]byte) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if JSONKind(obj) != '{' || json.Unmarshal(obj, &m) != nil {
		return nil
	}
	for name, kind := range fields {
		if JSONKind(m[name]) != kind {
			return nil
		}
	}
	return m
}

// IsCatalog reports whether body is a catalog Codex can read:
// `{"models":[…]}` with at least one valid, uniquely-slugged, listed entry.
// OpenAI's model list ({"data":[…]}) is none.
func IsCatalog(body []byte) bool {
	var doc struct {
		Models []json.RawMessage `json:"models"`
	}
	if json.Unmarshal(body, &doc) != nil || len(doc.Models) == 0 {
		return false
	}
	seen, listed := map[string]bool{}, false
	for _, raw := range doc.Models {
		m := FieldsOfKinds(raw, CatalogFields)
		var slug, visibility string
		var levels []json.RawMessage
		if m == nil || JSONKind(m["slug"]) != '"' || json.Unmarshal(m["slug"], &slug) != nil || strings.TrimSpace(slug) == "" ||
			seen[slug] || json.Unmarshal(m["visibility"], &visibility) != nil || json.Unmarshal(m["supported_reasoning_levels"], &levels) != nil ||
			FieldsOfKinds(m["truncation_policy"], map[string]byte{"mode": '"', "limit": 'i'}) == nil {
			return false
		}
		for _, level := range levels {
			if FieldsOfKinds(level, map[string]byte{"effort": '"', "description": '"'}) == nil {
				return false
			}
		}
		seen[slug] = true
		listed = listed || visibility == "list"
	}
	return listed
}

// ParseVersion reads `codex --version`'s "codex-cli 0.167.0": its first word
// that is a version, "0.167.0", or "0.168.0-" for a prerelease; "" if none.
func ParseVersion(out string) string {
	for _, word := range strings.Fields(out) {
		v, _, pre := strings.Cut(strings.SplitN(word, "+", 2)[0], "-")
		parts := strings.Split(v, ".")
		if len(parts) != 3 || slices.ContainsFunc(parts, func(p string) bool { _, err := strconv.Atoi(p); return err != nil }) {
			continue
		}
		if pre {
			return v + "-"
		}
		return v
	}
	return ""
}

// ReadsCatalog reports whether a codex of version reads a provider catalog by
// default; a prerelease of the first such version is treated as one that does not.
func ReadsCatalog(version string) bool {
	if version == "" {
		return false
	}
	v, pre := strings.CutSuffix(version, "-")
	var got [3]int
	for i, p := range strings.Split(v, ".") {
		got[i], _ = strconv.Atoi(p)
	}
	for i := range got {
		if got[i] != CatalogMinVersion[i] {
			return got[i] > CatalogMinVersion[i]
		}
	}
	return !pre
}

// ClientVersion is the client_version Codex sends for version: major.minor.patch
// without a prerelease suffix.
func ClientVersion(version string) string { return strings.TrimSuffix(version, "-") }
