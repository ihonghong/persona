// Package echomatch groups transcript items into user-message lines and matches pending sends
// against those lines or coalesced spans within a single line.
//
//persona:layer library
package echomatch

import (
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// TextLen is what an echo record keeps of a sent text; all retained words participate in matching.
	TextLen = 200
	// Prefix is the minimum shared prefix for a clipped record or page.
	Prefix = 12
	// SpanSends is the most sends one coalesced line is split among.
	SpanSends = 20
	// SpanItems is the largest line item count eligible for span splitting.
	SpanItems = 200

	clipNoteStart = "\n…（已截断" // i18n-ignore: the page's own truncation note, matched back
)

// Line is one transcript line's items as the apps see them.
type Line struct {
	key   string
	seq   int
	ts    time.Time
	items []proto.Item
}

// Key returns the shared line key before "#".
func (l Line) Key() string { return l.key }

// Seq returns the first item sequence number of the line.
func (l Line) Seq() int { return l.seq }

// TS returns the timestamp of the line's first item.
func (l Line) TS() time.Time { return l.ts }

// Items returns the transcript items belonging to the line.
func (l Line) Items() []proto.Item { return l.items }

// Send is the pure matching projection of a pending send record.
type Send struct {
	text    string
	literal string
	images  int
}

// NewSend constructs a matching projection for a pending send.
func NewSend(text, literal string, images int) Send {
	return Send{text: text, literal: literal, images: images}
}

type part struct {
	words []rune
	user  bool
	image bool
	cut   bool
}

var (
	boxChips = lazyre.New(`\[(Image|Pasted text) #\d+[^\]]*\]`)
	dropped  = []*lazyre.Regexp{
		transcript.ViewErrorsRe,                                  // the assistant's view feedback before the message
		lazyre.New(`(?s)<system-reminder>.*?</system-reminder>`), // a hook's context on the user's line
		lazyre.New(`(?s)<attached_images>.*?</attached_images>`),
		lazyre.New(`<[\\/]*pasted_content[^>]*>`),
		boxChips, // [Image #1], [Pasted text #2 …]
	}
)

// LineKey returns the transcript line identifier shared by items before "#".
func LineKey(id string) string {
	if i := strings.LastIndexByte(id, '#'); i >= 0 {
		return id[:i]
	}
	return id
}

// IsUserText reports whether it is user-authored text eligible for echo matching.
func IsUserText(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && it.ToolUseID == ""
}

// IsUserImage reports whether it is a user-authored image eligible for echo matching.
func IsUserImage(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindImage && it.ToolUseID == ""
}

// Lines groups items into the lines that can be a message's copy: ones with something the user wrote (not
// another session's message, not a tool's result), or the notice a /compact became.
func Lines(items []proto.Item, peerSender string) []Line {
	var out []Line
	at := map[string]int{}
	for _, it := range items {
		if IsUserText(it) {
			it.Text, _ = transcript.CutT3CodeNote(it.Text)
		}
		k := LineKey(it.ID)
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, Line{key: k, seq: it.Seq, ts: it.TS})
		}
		out[i].items = append(out[i].items, it)
	}
	return slices.DeleteFunc(out, func(ln Line) bool {
		for _, it := range ln.items {
			// Another session's message is not the user's send — except one signed peerSender: the node's own send
			// through a claude's peer inbox (claudepeer.go), which the session writes as a peer's message.
			if it.From != "" && it.From != peerSender || it.Task != nil {
				return true
			}
		}
		for _, it := range ln.items {
			if IsUserText(it) || IsUserImage(it) ||
				it.Role == "system" && it.Kind == proto.KindNotice && it.Text == transcript.CompactNotice {
				return false
			}
		}
		return true
	})
}

// Cap bounds text to TextLen runes without changing any of its words.
func Cap(s string) string {
	if rs := []rune(s); len(rs) > TextLen {
		s = string(rs[:TextLen])
	}
	return s
}

// Clip returns the bounded start of s without injected context notes.
func Clip(s string) string {
	return Cap(strings.TrimSpace(stripNotes(s)))
}

func stripNotes(s string) string {
	s = transcript.StripSnapshot(transcript.StripInterject(s))
	for _, re := range dropped {
		s = re.ReplaceAllString(s, "")
	}
	return transcript.StripAutomaticPromptContext(s)
}

// StripDecorations removes injected context notes and page truncation notes from s.
func StripDecorations(s string) string {
	s = stripNotes(s)
	if i := strings.LastIndex(s, clipNoteStart); i >= 0 {
		s = s[:i]
	}
	return s
}

// Words returns the whitespace-collapsed runes of s after stripping context decorations.
func Words(s string) []rune {
	return []rune(strings.Join(strings.Fields(StripDecorations(s)), ""))
}

func rawWords(s string) []rune {
	if i := strings.LastIndex(s, clipNoteStart); i >= 0 {
		s = s[:i]
	}
	return []rune(strings.Join(strings.Fields(s), ""))
}

func literalFits(literal string, line []proto.Item) bool {
	sent := rawWords(literal)
	if len(sent) == 0 {
		return false
	}
	var words, clipped []rune
	for _, it := range line {
		if IsUserText(it) {
			words = append(words, rawWords(it.Text)...)
			clipped = append(clipped, Words(it.Text)...)
		}
	}
	if len(words) == 0 {
		return false
	}
	if string(words) == string(sent) {
		return true
	}
	if len(clipped) != 0 {
		return false
	}
	return len([]rune(literal)) == TextLen && len(words) >= len(sent) && string(words[:len(sent)]) == string(sent)
}

// IsCompactSend reports whether s is a /compact slash command (bare or with instructions).
func IsCompactSend(s string) bool {
	s = transcript.StripInterject(s)
	for _, re := range dropped {
		s = re.ReplaceAllString(s, "")
	}
	f := strings.Fields(s)
	return len(f) > 0 && f[0] == "/compact"
}

func wordsMatch(words, sent []rune, clipped bool) bool {
	if !clipped || len(sent) < Prefix {
		return string(words) == string(sent)
	}
	n := min(len(words), len(sent))
	return n >= Prefix && string(words[:n]) == string(sent[:n])
}

// Fits reports whether line matches send r.
func Fits(r Send, line []proto.Item, inert func(string) string) bool {
	if r.literal != "" {
		return literalFits(r.literal, line)
	}
	if inert != nil {
		if normalized := inert(r.text); normalized != r.text {
			e := r
			e.text = normalized
			if Fits(e, line, inert) {
				return true
			}
		}
	}
	var words []rune
	user, notice := false, false
	clipped := len([]rune(r.text)) >= TextLen
	first := ""
	for _, it := range line {
		switch {
		case IsUserText(it):
			clipped = clipped || it.FullSize > len(it.Text) || strings.Contains(it.Text, clipNoteStart)
			if f := strings.Fields(it.Text); first == "" && len(f) > 0 {
				first = f[0]
			}
			words, user = append(words, Words(it.Text)...), true
		case IsUserImage(it):
			user = true
		case it.Role == "system" && it.Kind == proto.KindNotice && it.Text == transcript.CompactNotice:
			notice = true
		}
	}
	sent := Words(r.text)
	if !user {
		return notice && IsCompactSend(r.text)
	}
	if len(sent) == 0 {
		return r.images > 0 && len(words) == 0
	}
	if bare := strings.TrimSpace(r.text); strings.HasPrefix(bare, "/") && !strings.ContainsFunc(bare, unicode.IsSpace) && first == bare {
		return true
	}
	if wordsMatch(words, sent, clipped) {
		return true
	}
	// Antigravity prepends "/plan " to plain user prompts submitted while in plan mode.
	if first == "/plan" && !strings.HasPrefix(strings.TrimSpace(r.text), "/") && strings.HasPrefix(string(words), "/plan") {
		return wordsMatch(words[len("/plan"):], sent, clipped)
	}
	return false
}

// SplitSpans splits a coalesced line's items among a prefix of sends (>= 2 sends covering every item).
// It returns one item-ID slice per matched send in order, or nil when fewer than two sends fit.
func SplitSpans(items []proto.Item, sends []Send, inert func(string) string) [][]string {
	n := len(items)
	if n < 2 || n > SpanItems || len(sends) < 2 {
		return nil
	}
	parts := make([]part, n)
	for i, it := range items {
		switch {
		case IsUserText(it):
			parts[i] = part{words: Words(it.Text), user: true, cut: it.FullSize > 0}
		case IsUserImage(it):
			parts[i] = part{user: true, image: true}
		}
	}
	sent, whole := make([][]rune, len(sends)), make([]bool, len(sends))
	for k, r := range sends {
		sent[k] = Words(r.text)
		inertDiff := inert != nil && inert(r.text) != r.text
		whole[k] = r.literal != "" || strings.HasPrefix(strings.TrimSpace(r.text), "/") || inertDiff
	}
	start := make([][]int, len(sends)+1)
	for k := range start {
		start[k] = slices.Repeat([]int{-1}, n+1)
	}
	start[0][0] = 0
	most := 0
	for k := 1; k <= len(sends); k++ {
		reached := false
		for p := 0; p < n; p++ {
			if start[k-1][p] < 0 {
				continue
			}
			for e := p + 1; e <= n; e++ {
				if start[k][e] < 0 && partFits(sends[k-1], sent[k-1], whole[k-1], parts[p:e], items[p:e], inert) {
					start[k][e], reached = p, true
				}
			}
		}
		if !reached {
			break
		}
		if start[k][n] >= 0 {
			most = k
		}
	}
	if most < 2 {
		return nil
	}
	spans := make([][]string, most)
	for k, e := most, n; k > 0; k-- {
		p := start[k][e]
		var ids []string
		for _, it := range items[p:e] {
			if !slices.Contains(ids, it.ID) {
				ids = append(ids, it.ID)
			}
		}
		spans[k-1] = ids
		e = p
	}
	return spans
}

func partFits(r Send, sent []rune, whole bool, parts []part, items []proto.Item, inert func(string) string) bool {
	images, user, cut := 0, false, false
	var words []rune
	for _, p := range parts {
		if p.image {
			images++
		}
		user, cut = user || p.user, cut || p.cut
		words = append(words, p.words...)
	}
	if !user || images != r.images {
		return false
	}
	switch {
	case whole || cut:
		return Fits(r, items, inert)
	case len(sent) == 0:
		return len(words) == 0
	case len(sent) < Prefix:
		return string(words) == string(sent)
	}
	return len(words) >= len(sent) && string(words[:len(sent)]) == string(sent)
}
