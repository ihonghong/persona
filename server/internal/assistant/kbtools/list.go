package kbtools

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const listRowBytes = 300 // includes the newline

func listField(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func writeListRow(b *strings.Builder, lang i18n.Lang, x kb.Entry, rank, info string, provenance bool) {
	if x.Kind == kb.KindProject {
		// Project tags and status can crowd out the summary.
		x.Tags, x.Extra = nil, ""
		if !provenance {
			review := x.Freshness != nil && x.Freshness.NeedsReview
			if review {
				info = i18n.T(lang, "assistant-kb_tools.needs_review") + " "
			}
			info += `{"needs_review":` + strconv.FormatBool(review) + "}"
		}
	} else if info == "" {
		info = knowledge.BodyInfo(x)
	}

	// Reserve the structured suffix before fitting human-readable fields.
	// Never slice through a JSON object or a UTF-8 code point.
	if len(info) > 220 {
		// Unknown metadata from a newer source must not break row framing.
		info = `{"details_omitted":true}`
	}
	suffix := prefix(" ", info)
	room := listRowBytes - len(suffix) - len("-  ·   \n")
	id := textfmt.ClipBytes(listField(x.ID), max(room-40, room/2))
	room -= len(id)
	rank = textfmt.ClipBytes(listField(rank), min(48, room/2))
	room -= len(rank)
	title := textfmt.ClipBytes(listField(x.Name), room-min(room/3, len(x.OneLine)))
	room -= len(title)
	detail := listField(strings.Join(x.Tags, ",")) + " " + listField(x.Extra) + prefix(" — ", listField(x.OneLine))
	if x.Kind == kb.KindProject {
		detail = prefix("— ", listField(x.OneLine))
	}
	row := "- " + id + " · " + title + prefix(" ", rank) + " " + textfmt.ClipBytes(detail, room)
	b.WriteString(row)
	b.WriteString(suffix)
	if provenance && x.Kind == kb.KindProject {
		b.WriteString(" · ")
		knowledge.WriteProjectReview(b, lang, x.ProjectMode, x.Freshness, x.Sources)
	}
	b.WriteByte('\n')
}
