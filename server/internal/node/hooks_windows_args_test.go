package node

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestHookSettingsWindowsNativeArgs(t *testing.T) {
	const bin = `C:\Program Files\café\personad.exe`
	for _, dir := range []string{"", `C:\Users\café user\.persona`} {
		for _, assistant := range []bool{false, true} {
			native := hookSettingsForOS("windows", bin, dir, assistant)
			legacy := hookSettingsForOS("linux", bin, dir, assistant)
			events := native["hooks"].(map[string]any)
			if len(events) != 11 || events["PreCompact"] == nil || events["SubagentStop"] == nil {
				t.Fatalf("lost hook events: %v", events)
			}
			expectedArgs := []string{"hook"}
			if dir != "" {
				expectedArgs = append(expectedArgs, nodeclient.HomeFlag, dir)
			}
			before, _ := json.Marshal(legacy)
			darwin, _ := json.Marshal(withoutCuaGate(hookSettingsForOS("darwin", bin, dir, assistant)))
			if string(darwin) != string(before) {
				t.Fatal("non-Windows hook generation changed (beyond the Mac's Cua Driver gate)")
			}
			// Only command and args may differ: retain every event, matcher and timeout.
			for event, raw := range legacy["hooks"].(map[string]any) {
				args := expectedArgs
				if event == "PermissionRequest" {
					args = slices.Concat(expectedArgs, []string{nodeclient.ResultContextFlag})
				}
				for _, block := range raw.([]any) {
					for _, rawHook := range block.(map[string]any)["hooks"].([]any) {
						h := rawHook.(map[string]any)
						h["command"], h["args"] = bin, args
					}
				}
			}
			// Windows adds shell preferences; every hook event, matcher and timeout stays unchanged.
			delete(native, "env")
			delete(native, "defaultShell")
			got, _ := json.Marshal(native)
			want, _ := json.Marshal(legacy)
			if string(got) != string(want) {
				t.Fatalf("changed gate behavior:\n%s\n%s", got, want)
			}
		}
	}
}

// withoutCuaGate is settings without the Mac's Cua Driver gate entries (cua_gate.go): the Cua MCP matcher, and an
// Agent's Bash hook that only takes commands running cua-driver.
func withoutCuaGate(settings map[string]any) map[string]any {
	hooks := settings["hooks"].(map[string]any)
	var pre []any
	for _, block := range hooks["PreToolUse"].([]any) {
		b := block.(map[string]any)
		h := b["hooks"].([]any)[0].(map[string]any)
		cmd, _ := h["command"].(string)
		if b["matcher"] == cuaMCPMatcher || strings.Contains(cmd, " "+nodeclient.GateWordsFlag+" ") || strings.HasSuffix(cmd, " "+nodeclient.CuaOnlyFlag) {
			continue
		}
		pre = append(pre, block)
	}
	hooks["PreToolUse"] = pre
	return settings
}
