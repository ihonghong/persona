package settings

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestExternalDefaults(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	h := assistantwire.Hello{Assistant: assistantwire.Placement{MachineID: "a", Machines: []string{"a", "b"}, Launcher: "first"}}
	var files SourceFiles
	merge := func(raw string) DomainInputs {
		t.Helper()
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		_, inputs := files.Merge(h, file, 1440, t.Logf)
		return inputs
	}
	base := merge("{}")
	for _, tc := range []struct {
		name, body                 string
		view, profile, explanation bool
	}{
		{"no change", "{}", false, false, false},
		{"equal local machine", `{"assistant":{"machine":"a"}}`, true, false, true},
		{"equal local launcher", `{"assistant":{"launcher":"first"}}`, true, false, true},
		{"ignored machine", `{"assistant":{"machine":"missing"}}`, false, false, false},
		{"local default", `{"assistant":{"machine":"b","launcher":"second"}}`, true, true, true},
		{"notes", `{"assistant":{"notes":"local"}}`, true, false, true},
		{"voice", `{"assistant":{"outbound_voice_gate":"strict"}}`, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := merge(tc.body)
			c := Compare(base, in, SavedDefaults{})
			_, was := (SavedDefaults{}).resolve(base)
			_, now := (SavedDefaults{}).resolve(in)
			if c.View() != tc.view || c.Profile() != tc.profile || (was != now) != tc.explanation ||
				c.Context() || c.Extensions() || c.Language() || len(c.Launchers()) != 0 {
				t.Fatalf("change %+v, explanation %+v -> %+v", c, was, now)
			}
			notes, voice := "", proto.OutboundVoiceGateModeOff
			masked := Compare(base, in, Saved("b", "saved", &notes, &voice))
			if masked.View() || masked.Profile() || masked.MCP() || masked.SetupRelays() {
				t.Fatalf("masked fallback: %+v", masked)
			}
		})
	}
	in := merge(`{"assistant":{"launcher":"second"}}`)
	if bad := Compare(in, merge("{"), SavedDefaults{}); bad.View() {
		t.Fatal("lost last readable source")
	}
	h.Assistant.Machines[1] = "c"
	dropped := merge("{}")
	if c := Compare(base, dropped, Saved("b", "", nil, nil)); !c.Profile() || !c.Inventory() || !c.Context() || !c.MCP() || !c.SetupRelays() {
		t.Fatalf("lost prior inventory: %+v", c)
	}
}

func TestSourceConsumers(t *testing.T) {
	var f SourceFiles
	h := assistantwire.Hello{Assistant: assistantwire.Placement{MachineID: "a", Launcher: "first"}}
	merge := func() DomainInputs {
		_, inputs := f.Merge(h, "", 1440, t.Logf)
		return inputs
	}
	base := merge()
	h.Assistant.Launcher = "second"
	next := merge()
	v := Saved("", "", nil, nil)
	before, oldWhy := v.resolve(base)
	after, newWhy := v.resolve(next)
	if c := Compare(base, next, v); before == after || oldWhy != newWhy || !c.Profile() || c.MCP() || !c.SetupRelays() {
		t.Fatal("same source, new launcher did not change profile")
	}
	h.Locale = "ja"
	lang := merge()
	if c := Compare(next, lang, v); !c.Language() || !c.Extensions() || c.Context() || c.Profile() {
		t.Fatalf("language: %+v", c)
	}
	h.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{"a": {{Launcher: proto.Launcher{Name: "custom"}}}}
	catalog := merge()
	for _, c := range []SourceChanges{Compare(lang, catalog, v), Compare(catalog, lang, v)} {
		if !slices.Equal(c.Launchers(), []wireids.MachineID{"a"}) || !c.View() || !c.SetupRelays() ||
			c.MCP() || c.Profile() || c.Context() || c.Extensions() {
			t.Fatalf("launcher list: %+v", c)
		}
	}
}

func TestSourceMCPRoute(t *testing.T) {
	in := DomainInputs{defaults: defaults{machine: "a"}}
	for _, tc := range []struct {
		main, route string
		wake        bool
	}{
		{"", "b", false},
		{"chat", "a", false},
		{"chat", "b", true},
	} {
		before := SavedDefaults{}.WithMain(tc.main, "", "")
		after := before.WithMain(tc.main, tc.route, "")
		c := SourceChanges{}.withProfiles(in, in, before, after)
		if c.MCP() != tc.wake || c.SetupRelays() {
			t.Errorf("main %q route %q: %+v", tc.main, tc.route, c)
		}
	}
}

func TestSourceViewAndSupervisionPin(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	var files SourceFiles
	merge := func(dream bool, minutes *int, local string) DomainInputs {
		t.Helper()
		if err := os.WriteFile(file, []byte(local), 0600); err != nil {
			t.Fatal(err)
		}
		h := assistantwire.Hello{Assistant: assistantwire.Placement{MemoryDreaming: dream, SupervisionBatchMinutes: minutes}}
		_, in := files.Merge(h, file, 1440, t.Logf)
		return in
	}
	off, on, halfHour, zero := false, true, 30, 0
	base := merge(false, nil, "{}")
	memory := merge(true, nil, "{}")
	localOff := merge(false, nil, `{"assistant":{"memory_dreaming":false}}`)
	pin := merge(false, &halfHour, "{}")
	local := merge(false, nil, `{"assistant":{"supervision_batch_minutes":30}}`)
	immediate := merge(false, &zero, "{}")
	saved := SavedDefaults{}.WithPreferences(nil, &halfHour)
	for _, tc := range []struct {
		name           string
		from, to       DomainInputs
		saved          SavedDefaults
		view, schedule bool
	}{
		{"memory fallback", base, memory, saved, true, false},
		{"same value from file", base, localOff, saved, true, false},
		{"saved off", base, memory, saved.WithPreferences(&off, nil), false, false},
		{"saved on", memory, localOff, saved.WithPreferences(&on, nil), false, false},
		{"pin over equal saved value", base, pin, saved, true, true},
		{"same pin from file", pin, local, saved, true, true},
		{"hub masked by file", local, merge(false, &zero, `{"assistant":{"supervision_batch_minutes":30}}`), saved, false, false},
		{"explicit zero", pin, immediate, saved, true, true},
		{"unpin", immediate, base, saved, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Compare(tc.from, tc.to, tc.saved)
			if c.View() != tc.view || c.SupervisionPin() != tc.schedule || c.Profile() || c.MCP() || c.SetupRelays() || c.Context() || c.Extensions() {
				t.Fatalf("unexpected consumers: %+v", c)
			}
		})
	}
}
