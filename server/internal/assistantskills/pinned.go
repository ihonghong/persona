package assistantskills

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// PinnedSection reads shared skill descriptions for preparation and for the redacted size report. It resolves each
// name as List and LocateSharedSkill do for the directory's provisioned Selection: the same user, built-in and
// extension skills, precedence and opt-ins (a built-in the Selection leaves out is unavailable). It reads only SKILL.md
// inside those shared skill roots or the embedded built-ins, and does not import the skill body's instructions or
// frontmatter permissions.
// Optional budgets override the selection's own limit_bytes / item_limit_bytes; zero keeps today's 8 KiB and 2 KiB.
func PinnedSection(selection assistantwire.PinnedSkillSelection, provisioned Selection, budgets ...int) (string, *assistantwire.PinnedSkillSummaries) {
	if len(selection.Names) == 0 {
		return "", nil
	}
	limit, itemLimit := 8<<10, 2<<10
	if selection.LimitBytes > 0 {
		limit = selection.LimitBytes
	}
	if selection.ItemLimitBytes > 0 {
		itemLimit = selection.ItemLimitBytes
	}
	if len(budgets) > 0 && budgets[0] > 0 {
		limit = budgets[0]
	}
	if len(budgets) > 1 && budgets[1] > 0 {
		itemLimit = budgets[1]
	}
	report := &assistantwire.PinnedSkillSummaries{Limit: limit, ItemLimit: itemLimit,
		Items: make([]assistantwire.PinnedSkillSummary, 0, len(selection.Names))}
	var skills []prompts.AssistantPinnedSkill
	user := UserDir()
	shared := pinnedSharedSkills(user, provisioned)
	roots := openPinnedRoots()
	defer roots.close()
	overhead := len(prompts.RenderPinnedSharedSkills(selection.Language, nil))
	remaining := report.Limit - overhead
	for _, name := range selection.Names {
		item := assistantwire.PinnedSkillSummary{Name: name, Status: assistantwire.PinnedSkillUnavailable}
		if listed, ok := shared[name]; ok {
			if summary := pinnedSkillDescription(listed, user, roots); summary != "" {
				skill := prompts.AssistantPinnedSkill{Name: name}
				label := len(prompts.RenderPinnedSharedSkills(selection.Language, []prompts.AssistantPinnedSkill{skill})) - overhead
				budget := min(remaining, report.ItemLimit) - label
				item.Status = assistantwire.PinnedSkillOverBudget
				if budget > 0 {
					skill.Summary = summary
					item.Status = assistantwire.PinnedSkillIncluded
					if len(summary) > budget {
						skill.Summary = utf8Prefix(summary, budget)
						item.Status = assistantwire.PinnedSkillTruncated
					}
					if skill.Summary != "" {
						item.Bytes = label + len(skill.Summary)
						remaining -= item.Bytes
						skills = append(skills, skill)
					} else {
						item.Status = assistantwire.PinnedSkillOverBudget
					}
				}
			}
		}
		report.Items = append(report.Items, item)
	}
	if len(skills) == 0 {
		return "", report
	}
	section := prompts.RenderPinnedSharedSkills(selection.Language, skills)
	report.Bytes = len(section)
	return section, report
}

// pinnedSharedSkills maps each name once to the source sharedSkills lists first for selection, the same single source
// LocateSharedSkill selects for inspection.
func pinnedSharedSkills(user string, selection Selection) map[string]Skill {
	shared := map[string]Skill{}
	for _, skill := range sharedSkills(user, selection) {
		if _, ok := shared[skill.Name]; !ok {
			shared[skill.Name] = skill
		}
	}
	return shared
}

// pinnedRoots holds the shared on-disk skill roots opened confined to their directory, so a skill file that links
// outside its root is never read.
type pinnedRoots struct {
	user, plugins *os.Root
}

func openPinnedRoots() *pinnedRoots {
	roots := &pinnedRoots{}
	roots.user, _ = os.OpenRoot(UserDir())
	roots.plugins, _ = os.OpenRoot(PluginDir())
	return roots
}

func (r *pinnedRoots) close() {
	if r == nil {
		return
	}
	if r.user != nil {
		_ = r.user.Close()
	}
	if r.plugins != nil {
		_ = r.plugins.Close()
	}
}

// pinnedSkillDescription reads SKILL.md from the shared source the skill came from: the embedded built-in skills or
// the confined root of the user or extension skill directory.
func pinnedSkillDescription(skill Skill, user string, roots *pinnedRoots) string {
	if !validPluginSkillName(skill.Name) {
		return ""
	}
	_, embedded, dir := skill.location(user)
	if embedded != nil {
		st, err := fs.Stat(embedded, "SKILL.md")
		if err != nil || !st.Mode().IsRegular() {
			return ""
		}
		f, err := embedded.Open("SKILL.md")
		if err != nil {
			return ""
		}
		defer f.Close()
		return pinnedSkillSummary(f)
	}
	if dir == "" || roots == nil {
		return ""
	}
	switch skill.Source {
	case "user":
		return pinnedDescription(roots.user, skill.Name)
	case "plugin":
		return pinnedDescription(roots.plugins, skill.Name)
	}
	return ""
}

var skillSummaryEscapes = strings.NewReplacer("<", "‹", ">", "›", "`", "'")

func pinnedDescription(root *os.Root, name string) string {
	if root == nil || !validPluginSkillName(name) {
		return ""
	}
	path := filepath.Join(name, "SKILL.md")
	if st, err := root.Stat(path); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	f, err := root.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	return pinnedSkillSummary(f)
}

func pinnedSkillSummary(r io.Reader) string {
	header, err := readHeader(r)
	if err != nil {
		return ""
	}
	return skillSummaryEscapes.Replace(strings.ToValidUTF8(description(header), "�"))
}

func utf8Prefix(text string, n int) string {
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return strings.TrimSpace(text[:n])
}
