package uiplacementshttp

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type presentation struct {
	w.UIPlacementEntry
	Position int                    `json:"position,omitempty"`
	Limit    *int                   `json:"limit,omitempty"`
	Indent   *w.UIPlacementIndent   `json:"indent,omitempty"`
	Style    w.UIPlacementVariantID `json:"style,omitempty"`
}

type layoutDiff struct {
	target        w.UIPlacementTarget
	before, after presentation
}

func presentations(buckets []w.UIPlacementBucket, scopes []w.UIPlacementScope) (map[w.UIPlacementTarget]presentation, []w.UIPlacementTarget) {
	values := map[w.UIPlacementTarget]presentation{}
	var keys []w.UIPlacementTarget
	for _, b := range buckets {
		if !slices.Contains(scopes, b.Scope) {
			continue
		}
		t := region(b)
		if b.Limit != nil || b.Indent != nil || b.Variant != "" {
			values[t] = presentation{Limit: b.Limit, Indent: b.Indent, Style: b.Variant}
			keys = append(keys, t)
		}
		for i, e := range hosted(b) {
			t.ID = e.ID
			values[t] = presentation{UIPlacementEntry: e, Position: i + 1}
			keys = append(keys, t)
		}
	}
	return values, keys
}

func diffLayouts(before, after []w.UIPlacementBucket, scopes []w.UIPlacementScope) []layoutDiff {
	old, keys := presentations(before, scopes)
	next, added := presentations(after, scopes)
	for _, t := range added {
		if _, ok := old[t]; !ok {
			keys = append(keys, t)
		}
	}
	var changes []layoutDiff
	for _, t := range keys {
		if !reflect.DeepEqual(old[t], next[t]) {
			changes = append(changes, layoutDiff{t, old[t], next[t]})
		}
	}
	return changes
}

const layoutLocale = "assistant-settings_tool.layout_"

func layoutName(l i18n.Lang, id string) string {
	switch id {
	case "core/conversation.header", "core/conversation.new-segment", "core/conversation.tasks", "core/composer.actions", "core/composer.model":
		_, name, _ := strings.Cut(id, "/")
		return i18n.T(l, layoutLocale+strings.NewReplacer(".", "_", "-", "_").Replace(name))
	}
	return strings.NewReplacer(".", " ", "-", " ", "_", " ").Replace(strings.TrimPrefix(id, "core/"))
}

func (p presentation) describe(l i18n.Lang, order bool) string {
	var parts []string
	if p.Visibility.Valid() {
		parts = append(parts, i18n.T(l, layoutLocale+string(p.Visibility)))
	}
	if p.Slot != "" {
		parts = append(parts, layoutName(l, p.Slot.String()))
	}
	if p.Variant != "" {
		parts = append(parts, layoutName(l, p.Variant.String()))
	}
	if order && p.Position != 0 {
		parts = append(parts, fmt.Sprintf("#%d", p.Position))
	}
	if p.Limit != nil {
		parts = append(parts, i18n.T(l, layoutLocale+"limit", i18n.Args{"count": *p.Limit}))
	}
	if p.Style != "" {
		parts = append(parts, p.Style.String())
	}
	if p.Indent != nil {
		if p.Indent.HeadingUnits != nil {
			parts = append(parts, i18n.T(l, layoutLocale+"heading", i18n.Args{"count": *p.Indent.HeadingUnits}))
		}
		if p.Indent.RowUnits != nil {
			parts = append(parts, i18n.T(l, layoutLocale+"row", i18n.Args{"count": *p.Indent.RowUnits}))
		}
		if p.Indent.Anchor != "" {
			parts = append(parts, string(p.Indent.Anchor))
		}
	}
	if len(parts) == 0 {
		return i18n.T(l, layoutLocale+"unset")
	}
	return strings.Join(parts, " · ")
}

// Card summarizes the actual projected difference, including implicit adoption and reorder.
func (p *proposal) Card(l i18n.Lang) string {
	var lines []string
	for i, d := range p.changes {
		if i == 8 {
			lines = append(lines, i18n.T(l, layoutLocale+"others", i18n.Args{"count": len(p.changes) - i}))
			break
		}
		t := d.target
		name := layoutName(l, t.RegionID.String()) + " (" + t.Scope.String() + ")"
		if t.ID != "" {
			name += " · " + layoutName(l, t.ID.String())
		}
		order := d.before.Position != d.after.Position
		lines = append(lines, name+" · "+d.before.describe(l, order)+" → "+d.after.describe(l, order))
	}
	return strings.Join(lines, "\n")
}
