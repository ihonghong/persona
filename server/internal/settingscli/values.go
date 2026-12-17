package settingscli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/clitext"
)

func sensitive(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		return false
	}
	for _, part := range []string{"secret", "password", "api_key", "api-key", "apikey", "credential", "pairing", "pair_code", "device_pair"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	// Delegate token-named keys to settings.SensitiveKey so numeric *_auto_compact_tokens
	// thresholds stay aligned with the server policy while unknown token keys remain redacted.
	if strings.Contains(key, "token") {
		return settings.SensitiveKey("assistant." + strings.TrimPrefix(key, "assistant."))
	}
	return false
}

func protected(key string) bool {
	switch strings.ToLower(key) {
	case "internal_fleet_autonomy", "orchestration_policy", "confirm_autonomous", "auto_approve_reversible_settings",
		"standing_authorizations", "permission_defaults", "default_permission_mode", "readonly_mode", "leader_acceptance_prompt", "auto_review_focus_prompt":
		return true
	}
	return sensitive(key)
}

var uiLabIDs = settings.UILabIDs()

// Only classify Labs advertised by the assistant profile. Browser preferences stay local.
func labGroup(key string) string {
	if slices.Contains(uiLabIDs, key) {
		return "UI"
	}
	switch key {
	case "visual_answers_density", "intelligent_ui_v1", "visual_answers_lane2b":
		return "Visual answers"
	case "work_guide", "agents_highlights", "timeline_highlights", "readable_work_rows", "collaboration_roles",
		"covered_by_task", "worktree_build_cache", "health_strength_atlas", "sidebar_derived_nav", "workspace_checkpoint_rewind":
		return "Assistant"
	case "tasks_kernel":
		return "Graduated"
	}
	return ""
}

func access(key string, v any) string {
	if protected(key) {
		return "protected (read-only)"
	}
	if labGroup(key) == "Graduated" || strings.HasPrefix(key, "expected_") {
		return "read-only"
	}
	switch key {
	case "manager", "cwd", "notes_effective", "conversation_groups_conditional", "conversation_pins_supported", "conversation_pins_orthogonal", "pinned_conversations", "pinned_directions_migrated", "workspace_naming_version",
		"background_supervisor", "background_supervisor_announced", "background_supervisor_at", "background_supervisor_machine_id",
		"chat_reply_hinted", "dictation_transcription_ready", "meeting_transcription_ready", "former_main", "limit_fallbacks_off",
		"machine_handoffs", "main_machine_id", "main_rotated_from", "orchestration_policy_notice", "settings_revision":
		return "read-only"
	}
	switch v.(type) {
	case bool, string, float64:
		return "editable"
	case nil:
		if labGroup(key) == "UI" {
			return "editable"
		}
	}
	return "read-only"
}

func settingValue(key string, old any, op, raw string) (any, error) {
	if protected(key) {
		return nil, ErrProtected
	}
	if access(key, old) != "editable" {
		return nil, errors.New("read-only setting")
	}
	value := strings.ToLower(strings.TrimSpace(raw))
	reset := value == "unset" || value == "default" || value == "null"
	if key == "visual_answers_density" {
		if reset {
			return "auto", nil
		}
		switch value {
		case "auto", "compact", "text_only":
			return value, nil
		}
		return nil, errors.New("expected auto, compact or text_only")
	}
	_, boolean := old.(bool)
	if boolean || labGroup(key) == "UI" {
		if reset && labGroup(key) == "UI" {
			return nil, nil
		}
		switch value {
		case "on", "true", "1":
			return true, nil
		case "off", "false", "0":
			return false, nil
		}
		return nil, errors.New("expected on or off for this switch")
	}
	if op != "set" {
		return nil, errors.New("use set for this setting")
	}
	if _, number := old.(float64); number {
		n, err := strconv.ParseInt(value, 10, 53)
		if err != nil {
			return nil, errors.New("expected an integer")
		}
		return float64(n), nil
	}
	return raw, nil
}

func encoded(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func visible(key string, v any) any {
	if sensitive(key) {
		return "[redacted]"
	}
	switch x := v.(type) {
	case map[string]any:
		for k, item := range x {
			x[k] = visible(k, item)
		}
	case []any:
		for i, item := range x {
			x[i] = visible("", item)
		}
	}
	return v
}

func showSetting(out io.Writer, key string, v any, machine bool) error {
	mode := access(key, v)
	v = visible(key, v)
	if machine {
		return json.NewEncoder(out).Encode(map[string]any{"key": key, "value": v, "access": mode})
	}
	_, err := fmt.Fprintf(out, "%s = %s (%s)\n", clitext.Inert(key), encoded(v), mode)
	return err
}

func listSettings(out io.Writer, data map[string]any, query string, grouped, labs, boolean, machine bool) error {
	type entry struct {
		Key    string `json:"key"`
		Value  any    `json:"value"`
		Group  string `json:"group,omitempty"`
		Access string `json:"access"`
	}
	rows := []entry{}
	for _, key := range slices.Sorted(maps.Keys(data)) {
		group := labGroup(key)
		v := data[key]
		_, isBool := v.(bool)
		if !strings.Contains(strings.ToLower(key), query) || (grouped || labs) && group == "" || boolean && !isBool && group != "UI" {
			continue
		}
		mode := access(key, v)
		v = visible(key, v)
		switch x := v.(type) {
		case string:
			if r := []rune(x); len(r) > 64 {
				v = string(r[:64]) + "…"
			}
		case map[string]any, []any:
			v = "[use get for details]"
		}
		rows = append(rows, entry{key, v, group, mode})
	}
	if grouped {
		slices.SortStableFunc(rows, func(a, b entry) int { return strings.Compare(a.Group, b.Group) })
	}
	if machine {
		return json.NewEncoder(out).Encode(rows)
	}
	var previous string
	for _, row := range rows {
		if grouped && previous != row.Group {
			if _, err := fmt.Fprintf(out, "[%s]\n", row.Group); err != nil {
				return err
			}
			previous = row.Group
		}
		text := encoded(row.Value)
		if row.Group != "" {
			switch row.Value {
			case true:
				text = "on"
			case false:
				text = "off"
			case nil:
				text = "unset (default)"
			}
		}
		if _, err := fmt.Fprintf(out, "%s = %s (%s)\n", clitext.Inert(row.Key), text, row.Access); err != nil {
			return err
		}
	}
	return nil
}
