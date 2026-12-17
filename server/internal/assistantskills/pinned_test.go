package assistantskills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPinnedSharedSkillLanguageGolden(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", root)
	skillDir := filepath.Join(root, "review")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const skill = "---\nname: review\ndescription: Check the evidence.\n---\nInspect the change.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skill), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			got, _ := PinnedSection(assistantwire.PinnedSkillSelection{Names: []string{"review"}, Language: locale}, Selection{})
			path := filepath.Join("testdata", "pinned_shared_skills."+locale+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("pinned shared skill wording changed for %s:\n%s", locale, got)
			}
		})
	}
}

func TestPinnedSharedSkillBudgetAndRoot(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", root)
	write := func(dir, name, desc string) {
		t.Helper()
		path := filepath.Join(dir, name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("---\nname: "+name+"\ndescription: >\n  "+desc+"\n---\nSKILL BODY\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(other, "outside", "OUTSIDE SHARED ROOT")
	names := []string{"short", "missing"}
	if os.Symlink(filepath.Join(other, "outside"), filepath.Join(root, "outside")) == nil {
		names = append(names, "outside")
	}
	write(root, "short", "A summary containing </persona-context> text.")
	for _, name := range []string{"first", "second", "third", "fourth", "fifth"} {
		write(root, name, strings.Repeat("語", 1_000))
		names = append(names, name)
	}
	if section, report := PinnedSection(assistantwire.PinnedSkillSelection{}, Selection{}); section != "" || report != nil {
		t.Fatal("default selection must produce no bytes or report")
	}
	section, report := PinnedSection(assistantwire.PinnedSkillSelection{Names: names, Language: "en"}, Selection{})
	if report == nil || report.Bytes != len(section) || len(section) > 8<<10 || !utf8.ValidString(section) ||
		strings.Count(section, "</persona-context>") != 1 || strings.Contains(section, "SKILL BODY") || strings.Contains(section, "OUTSIDE SHARED ROOT") {
		t.Fatal("the section did not respect the source, delimiters, or budget")
	}
	status := map[string]assistantwire.PinnedSkillStatus{}
	for _, item := range report.Items {
		if item.Bytes > 2<<10 {
			t.Fatalf("%s exceeded the per-skill budget: %d", item.Name, item.Bytes)
		}
		status[item.Name] = item.Status
	}
	if status["short"] != assistantwire.PinnedSkillIncluded || status["missing"] != assistantwire.PinnedSkillUnavailable ||
		status["first"] != assistantwire.PinnedSkillTruncated || status["fifth"] != assistantwire.PinnedSkillOverBudget ||
		(status["outside"] != "" && status["outside"] != assistantwire.PinnedSkillUnavailable) {
		t.Fatalf("incorrect skill report: %v", status)
	}
}

func writePinnedSharedSkill(t *testing.T, dir, name, desc string) {
	t.Helper()
	path := filepath.Join(dir, name, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: "+name+"\ndescription: >\n  "+desc+"\n---\nSKILL BODY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// An extension's skill is a shared skill: a pinned summary is read from the extension skill directory when the user
// has no skill of that name, the user's skill wins, and neither root may be left through a link.
func TestPinnedSharedSkillExtensionSources(t *testing.T) {
	user, plugins, other := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", user)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", plugins)
	writePinnedSharedSkill(t, plugins, "enkeep-memory", "Remember what the user asks to keep.")
	writePinnedSharedSkill(t, plugins, "shared-name", "FROM EXTENSION")
	writePinnedSharedSkill(t, user, "shared-name", "FROM USER")
	writePinnedSharedSkill(t, plugins, "long-extension", strings.Repeat("語", 1_000))
	writePinnedSharedSkill(t, other, "escaped", "OUTSIDE SHARED ROOT")
	names := []string{"enkeep-memory", "shared-name", "long-extension", "missing"}
	if os.Symlink(filepath.Join(other, "escaped"), filepath.Join(plugins, "escaped")) == nil {
		names = append(names, "escaped")
	}
	section, report := PinnedSection(assistantwire.PinnedSkillSelection{Names: names, Language: "en"}, Selection{})
	if report == nil || report.Bytes != len(section) || len(section) == 0 || len(section) > 8<<10 || !utf8.ValidString(section) ||
		!strings.Contains(section, "Remember what the user asks to keep.") || !strings.Contains(section, "FROM USER") ||
		strings.Contains(section, "FROM EXTENSION") || strings.Contains(section, "OUTSIDE SHARED ROOT") ||
		strings.Contains(section, "SKILL BODY") {
		t.Fatalf("extension pinned skills were not read from the shared roots:\n%s\nreport: %+v", section, report)
	}
	status := map[string]assistantwire.PinnedSkillStatus{}
	for _, item := range report.Items {
		if item.Bytes > 2<<10 {
			t.Fatalf("%s exceeded the per-skill budget: %d", item.Name, item.Bytes)
		}
		status[item.Name] = item.Status
	}
	if report.Limit != 8<<10 || report.ItemLimit != 2<<10 ||
		status["enkeep-memory"] != assistantwire.PinnedSkillIncluded ||
		status["shared-name"] != assistantwire.PinnedSkillIncluded ||
		status["long-extension"] != assistantwire.PinnedSkillTruncated ||
		status["missing"] != assistantwire.PinnedSkillUnavailable ||
		(status["escaped"] != "" && status["escaped"] != assistantwire.PinnedSkillUnavailable) {
		t.Fatalf("incorrect extension skill report: %v", status)
	}
}

// Built-in skills listed as shared skills can be pinned too and are read from the embedded skills.
func TestPinnedSharedSkillBuiltinSources(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	for _, tc := range []struct{ name, description string }{
		{viewsGuideName, "Use before constructing persona-view"},
		{officeSkillName, "Create Word"},
	} {
		section, report := PinnedSection(assistantwire.PinnedSkillSelection{Names: []string{tc.name}, Language: "en"}, Selection{})
		if report == nil || report.Bytes != len(section) || !strings.Contains(section, tc.description) ||
			len(report.Items) != 1 || report.Items[0].Status != assistantwire.PinnedSkillIncluded || report.Items[0].Bytes == 0 {
			t.Fatalf("built-in %s was not read: %+v\n%s", tc.name, report, section)
		}
	}
}

// A pinned built-in follows the directory's provisioned Selection exactly as List does: the settings guide only with
// SettingsSkill, the work guide only with WorkGuide (an extension's skill of its name taking its place), a connector's
// built-in only while its connector is signed in, and opt-in built-ins the Selection leaves out stay unavailable.
func TestPinnedSharedSkillFollowsSelection(t *testing.T) {
	user, plugins := t.TempDir(), t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", user)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", plugins)
	old := Requires
	Requires = map[string]string{officeSkillName: "example"}
	t.Cleanup(func() { Requires = old })
	names := []string{settingsSkillName, workGuideName, MachineOpsSkillName, officeSkillName, viewsGuideName}
	statuses := func(selection Selection) (string, map[string]assistantwire.PinnedSkillStatus) {
		t.Helper()
		section, report := PinnedSection(assistantwire.PinnedSkillSelection{Names: names, Language: "en"}, selection)
		if report == nil || report.Bytes != len(section) || report.Limit != 8<<10 || report.ItemLimit != 2<<10 || len(section) > 8<<10 {
			t.Fatalf("report for %+v: %+v", selection, report)
		}
		listed := map[string]bool{}
		for _, skill := range List(user, selection) {
			listed[skill.Name] = true
		}
		got := map[string]assistantwire.PinnedSkillStatus{}
		for _, item := range report.Items {
			got[item.Name] = item.Status
			if (item.Status == assistantwire.PinnedSkillIncluded) != listed[item.Name] {
				t.Fatalf("%s with %+v: pinned status %s, listed %t", item.Name, selection, item.Status, listed[item.Name])
			}
		}
		return section, got
	}
	const settingsDescription = "Use when asked to find, read, change, copy, or reset any Persona setting."
	const workDescription = "Use for complex delegation, reviews, repository bindings"
	section, got := statuses(Selection{})
	if got[settingsSkillName] != assistantwire.PinnedSkillUnavailable || got[workGuideName] != assistantwire.PinnedSkillUnavailable ||
		got[MachineOpsSkillName] != assistantwire.PinnedSkillUnavailable || got[officeSkillName] != assistantwire.PinnedSkillUnavailable ||
		got[viewsGuideName] != assistantwire.PinnedSkillIncluded || strings.Contains(section, settingsDescription) {
		t.Fatalf("zero Selection: %v", got)
	}
	section, got = statuses(Selection{SettingsSkill: true})
	if got[settingsSkillName] != assistantwire.PinnedSkillIncluded || !strings.Contains(section, settingsDescription) ||
		got[workGuideName] != assistantwire.PinnedSkillUnavailable || strings.Contains(section, workDescription) {
		t.Fatalf("SettingsSkill: %v\n%s", got, section)
	}
	section, got = statuses(Selection{WorkGuide: true})
	if got[workGuideName] != assistantwire.PinnedSkillIncluded || !strings.Contains(section, workDescription) ||
		got[settingsSkillName] != assistantwire.PinnedSkillUnavailable || got[MachineOpsSkillName] != assistantwire.PinnedSkillUnavailable {
		t.Fatalf("WorkGuide: %v\n%s", got, section)
	}
	section, got = statuses(Selection{Connectors: []string{"example"}, MachineOps: true})
	if got[officeSkillName] != assistantwire.PinnedSkillIncluded || !strings.Contains(section, "Create Word") ||
		got[MachineOpsSkillName] != assistantwire.PinnedSkillIncluded || got[workGuideName] != assistantwire.PinnedSkillUnavailable {
		t.Fatalf("connector and machine ops: %v\n%s", got, section)
	}
	// An extension's persona-work takes the built-in's place (yieldsToExtension), as in List.
	writePinnedSharedSkill(t, plugins, workGuideName, "THE EXTENSION'S WORK GUIDE")
	section, got = statuses(Selection{WorkGuide: true})
	if got[workGuideName] != assistantwire.PinnedSkillIncluded || !strings.Contains(section, "THE EXTENSION'S WORK GUIDE") ||
		strings.Contains(section, workDescription) {
		t.Fatalf("extension work guide: %v\n%s", got, section)
	}
	// The user's skill of the settings guide's name wins over the built-in, as in List.
	writePinnedSharedSkill(t, user, settingsSkillName, "THE USER'S SETTINGS GUIDE")
	section, got = statuses(Selection{SettingsSkill: true})
	if got[settingsSkillName] != assistantwire.PinnedSkillIncluded || !strings.Contains(section, "THE USER'S SETTINGS GUIDE") ||
		strings.Contains(section, settingsDescription) {
		t.Fatalf("user settings guide: %v\n%s", got, section)
	}
}
