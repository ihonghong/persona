package dispatchguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	dispatchGuardMaxTargets = 32
	dispatchGuardMaxIDRunes = 256
	dispatchGuardMaxExpiry  = time.Hour
)

// Clone returns an independent copy of the policy and every nested deny list.
func CloneDispatchGuard(g assistantwire.DispatchGuard) assistantwire.DispatchGuard {
	out := g
	out.Targets = make([]assistantwire.DispatchGuardTarget, len(g.Targets))
	for i, target := range g.Targets {
		out.Targets[i] = target
		out.Targets[i].Deny = append([]string(nil), target.Deny...)
	}
	return out
}

func validDispatchGuardID(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && len([]rune(s)) <= dispatchGuardMaxIDRunes &&
		!strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// Validate checks a policy before storing or using it. allowNoExpiry distinguishes full credentials from extensions.
func ValidateDispatchGuard(g assistantwire.DispatchGuard, allowNoExpiry bool, now time.Time) error {
	if g.Enabled && len(g.Targets) == 0 {
		return errors.New("an enabled dispatch guard needs at least one target")
	}
	if len(g.Targets) > dispatchGuardMaxTargets {
		return fmt.Errorf("dispatch_guard.targets has %d entries; at most %d", len(g.Targets), dispatchGuardMaxTargets)
	}
	seenTargets := map[string]bool{}
	for i, target := range g.Targets {
		if !validDispatchGuardID(target.MachineID) || !validDispatchGuardID(target.SessionID) {
			return fmt.Errorf("dispatch_guard.targets[%d] needs non-empty machine_id and session_id", i)
		}
		key := target.MachineID + "\x00" + target.SessionID
		if seenTargets[key] {
			return fmt.Errorf("dispatch_guard.targets[%d] repeats a target", i)
		}
		seenTargets[key] = true
		if len(target.Deny) == 0 {
			return fmt.Errorf("dispatch_guard.targets[%d].deny is empty", i)
		}
		seenTools := map[string]bool{}
		for _, name := range target.Deny {
			if !slices.Contains(assistantwire.DispatchGuardTools, name) || seenTools[name] {
				return fmt.Errorf("dispatch_guard.targets[%d].deny has an unsupported or repeated entry", i)
			}
			seenTools[name] = true
		}
	}
	if g.ExpiresAt != nil {
		if !g.ExpiresAt.After(now) {
			return errors.New("dispatch_guard.expires_at must be in the future")
		}
		if !allowNoExpiry && g.ExpiresAt.After(now.Add(dispatchGuardMaxExpiry)) {
			return errors.New("dispatch_guard.expires_at must be at most one hour ahead")
		}
	} else if !allowNoExpiry && g.Enabled && len(g.Targets) > 0 {
		return errors.New("an enabled dispatch guard written by an extension needs expires_at")
	}
	return nil
}

// AllDispatchGuardTools returns the complete dispatch-tool denial set used when a policy cannot be read or validated.
func AllDispatchGuardTools() map[string]bool {
	out := make(map[string]bool, len(assistantwire.DispatchGuardTools))
	for _, name := range assistantwire.DispatchGuardTools {
		out[name] = true
	}
	return out
}

// Denied returns the effective denial set for one conversation. valid is false when an enabled policy is invalid;
// disabled, expired and non-target policies return an empty set with valid true.
func DeniedDispatchGuard(g assistantwire.DispatchGuard, machine, session string, now time.Time) (denied map[string]bool, valid bool) {
	if !g.Enabled || g.ExpiresAt != nil && !g.ExpiresAt.After(now) {
		return nil, true
	}
	if err := ValidateDispatchGuard(g, true, now); err != nil {
		return AllDispatchGuardTools(), false
	}
	denied = map[string]bool{}
	for _, target := range g.Targets {
		if target.MachineID != machine || target.SessionID != session {
			continue
		}
		for _, name := range target.Deny {
			denied[name] = true
		}
	}
	return denied, true
}

// StrictDispatchGuardJSON decodes one value while rejecting duplicate, unknown and differently cased fields at every
// level, including targets, before any occurrence can be decoded and dropped.
func StrictDispatchGuardJSON(data []byte, out any) error {
	if err := rejectDuplicateDispatchGuardKeys(data); err != nil {
		return err
	}
	if err := rejectNonCanonicalDispatchGuardKeys(data, reflect.TypeOf(out)); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return i18n.Err("assistant-dispatch_guard.invalid_json")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return i18n.Err("assistant-dispatch_guard.invalid_json")
	}
	return nil
}

// rejectDuplicateDispatchGuardKeys validates every object occurrence before RawMessage decoding can discard an earlier
// duplicate wrapper or targets value. A malformed earlier occurrence is never allowed to reach normalization.
func rejectDuplicateDispatchGuardKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := walkDispatchGuardJSONValue(dec); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return i18n.Err("assistant-dispatch_guard.invalid_json")
	}
	return nil
}

func walkDispatchGuardJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return i18n.Err("assistant-dispatch_guard.invalid_json")
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			rawKey, err := dec.Token()
			if err != nil {
				return i18n.Err("assistant-dispatch_guard.invalid_json")
			}
			key, ok := rawKey.(string)
			if !ok {
				return i18n.Err("assistant-dispatch_guard.invalid_json")
			}
			if seen[key] {
				return i18n.Err("assistant-dispatch_guard.duplicate_key", i18n.Args{"key": key})
			}
			seen[key] = true
			if err := walkDispatchGuardJSONValue(dec); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return i18n.Err("assistant-dispatch_guard.invalid_json")
		}
	case '[':
		for dec.More() {
			if err := walkDispatchGuardJSONValue(dec); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return i18n.Err("assistant-dispatch_guard.invalid_json")
		}
	}
	return nil
}

var (
	dispatchGuardRawMessageType = reflect.TypeFor[json.RawMessage]()
	dispatchGuardTimeType       = reflect.TypeFor[time.Time]()
)

// rejectNonCanonicalDispatchGuardKeys requires exact JSON field names. encoding/json otherwise accepts case aliases,
// which can replace an earlier malformed occurrence before normalization sees it.
func rejectNonCanonicalDispatchGuardKeys(data []byte, t reflect.Type) error {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return i18n.Err("assistant-dispatch_guard.invalid_json")
	}
	return checkCanonicalDispatchGuardKeys(v, t)
}

func checkCanonicalDispatchGuardKeys(v any, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == dispatchGuardRawMessageType || t == dispatchGuardTimeType {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		obj, ok := v.(map[string]any)
		if !ok {
			return nil // a value of the wrong type is left to the decoder
		}
		for key, value := range obj {
			field, ok := canonicalDispatchGuardField(t, key)
			if !ok {
				return i18n.Err("assistant-dispatch_guard.invalid_json")
			}
			if err := checkCanonicalDispatchGuardKeys(value, field.Type); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		items, ok := v.([]any)
		if !ok {
			return nil
		}
		for _, item := range items {
			if err := checkCanonicalDispatchGuardKeys(item, t.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}

func canonicalDispatchGuardField(t reflect.Type, key string) (reflect.StructField, bool) {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		if name == key {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

// NormalizeDispatchGuard distinguishes a missing/null policy from an explicit disable or empty-target clear. Empty
// targets always clear; only non-empty policies need enabled.
func NormalizeDispatchGuard(data []byte) (assistantwire.DispatchGuard, error) {
	var in struct {
		Enabled   *bool           `json:"enabled"`
		ExpiresAt *time.Time      `json:"expires_at"`
		Targets   json.RawMessage `json:"targets"`
	}
	if err := StrictDispatchGuardJSON(data, &in); err != nil {
		return assistantwire.DispatchGuard{}, err
	}
	var g assistantwire.DispatchGuard
	if in.Enabled != nil {
		g.Enabled = *in.Enabled
	}
	g.ExpiresAt = in.ExpiresAt
	if len(in.Targets) == 0 {
		if in.Enabled == nil || g.Enabled {
			return assistantwire.DispatchGuard{}, i18n.Err("assistant-dispatch_guard.targets_required")
		}
		g.Targets = []assistantwire.DispatchGuardTarget{}
		g.ExpiresAt = nil // an explicit disable is also a clear
		return g, nil
	}
	if bytes.Equal(bytes.TrimSpace(in.Targets), []byte("null")) {
		return assistantwire.DispatchGuard{}, i18n.Err("assistant-dispatch_guard.targets_null")
	}
	if err := StrictDispatchGuardJSON(in.Targets, &g.Targets); err != nil {
		return assistantwire.DispatchGuard{}, err
	}
	if len(g.Targets) == 0 {
		g.Enabled = false
		g.ExpiresAt = nil
		g.Targets = []assistantwire.DispatchGuardTarget{}
		return g, nil
	}
	if in.Enabled == nil {
		return assistantwire.DispatchGuard{}, i18n.Err("assistant-dispatch_guard.enabled_required")
	}
	return g, nil
}
