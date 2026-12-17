package livesnapshot

import (
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Space builds from an allowlist. Never render the global snapshot in a
// named space, even when a kind requests engineering detail.
func Space(c prompts.SpaceContext, slug, session, mode string, projects []string, snap *prompts.Snapshot, limit int) string {
	if mode == "none" {
		return ""
	}
	text := prompts.RenderSpaceContext(c)
	l := i18n.Lang(c.Language)
	switch c.Language {
	case i18n.En.Name():
		l = i18n.En
	case i18n.Ja.Name():
		l = i18n.Ja
	}
	if len(projects) > 0 {
		text += "\n- " + i18n.T(l, "assistant-memory.projects", i18n.Args{"projects": prompts.ContextBody(strings.Join(projects, ", "))})
	}
	if snap == nil || session == "" {
		return textfmt.Cut(text, limit)
	}
	active, waiting, open := 0, 0, 0
	for _, agent := range snap.Working {
		if agent.Space == slug {
			active++
		}
	}
	for _, a := range snap.Approvals {
		if owns(session, a.Owner) {
			waiting++
		}
	}
	for _, t := range snap.OpenTodos {
		if owns(session, t.Owner) {
			open++
		}
	}
	text += "\n- " + i18n.T(l, "assistant-memory.space_activity", i18n.Args{"active": active, "waiting": waiting, "open": open})
	if mode == "engineering" {
		// Scope also removes origin titles and links from other conversations.
		view := Scope(prompts.Snapshot{Now: c.Now, Zone: c.Zone, Language: c.Language, Tasks: snap.Tasks, Approvals: snap.Approvals, OpenTodos: snap.OpenTodos, Unaccepted: snap.Unaccepted}, session)
		if len(view.Tasks)+len(view.Approvals)+len(view.OpenTodos)+len(view.Unaccepted) > 0 {
			// The space header already supplies the clock in the user's language.
			if _, details, ok := strings.Cut(Fit(view, limit), "\n"); ok && details != "" {
				text += "\n" + details
			}
		}
	}
	return textfmt.Cut(text, limit)
}
