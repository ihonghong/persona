package tuisubmit

import (
	"bytes"
	"encoding/json"
	"html"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// pastedBlock strips the <pasted_content id="…">…</pasted_content id="…">
// wrapper Claude Code writes around a long paste. Observed transcripts carry
// the id on BOTH the opening and the closing tag (e.g. </pasted_content
// id="f967">), so the close must accept attributes too.
var pastedBlock = lazyre.New(`(?s)<pasted_content(?:\s+id="[^"]*")?\s*>(.*?)</pasted_content(?:\s+id="[^"]*")?\s*>`)

// anyTag removes an XML-ish tag while keeping the text inside it. Claude Code
// normalizes context tags on persist: it strips attributes from the leading
// <persona-context kind=… title=…> (the live transcript shows the bare tag), so
// comparing raw prefixes that include the tag syntax cannot match the pasted
// source. Dropping the tags (and decoding entities) makes both sides compare
// the same surviving words. Only real tags are matched, so code such as "a < b"
// is left intact.
var anyTag = lazyre.New(`</?[A-Za-z][^>]*>`)

// promptWords is how many normalized leading runes of the prompt must match a
// transcript line, mirroring node.promptWatch.
const promptWords = 24

// transcript watches one transcript file for the prompt pasted after a known
// byte offset. It is the assistant-tui counterpart of node.promptWatch.
type transcript struct {
	path       string
	off        int64
	want       []rune
	hasSeen    bool
	isKnown    bool // false until the file exists and can be watched
	verifiable bool // false for picture-only prompts the transcript stores as image blocks
	rest       []byte
	// since bounds a head scan when the path is discovered only after the
	// prompt is already on disk. It is the paste instant; zero disables the
	// time bound (offset-only watch or direct unit construction).
	since time.Time
}

// scanTimeSkew tolerates the small clock/ordering gap between the paste stamp
// and the timestamp Claude Code writes on the persisted user row.
const scanTimeSkew = 2 * time.Second

// imagePlaceholder matches the "[Image attached: /path]" lines tuiMessageText
// turns image blocks into; they are pasted as path text but the transcript
// keeps the picture as an image block, so word matching cannot prove them.
var imagePlaceholder = lazyre.New(`\[Image attached:[^\]]*\]`)

func newTranscript(path string, off int64, want string) *transcript {
	prose := imagePlaceholder.ReplaceAllString(want, "")
	t := &transcript{path: path, off: off, want: normalizedPrefix(prose), isKnown: path != ""}
	// A prompt with no words outside image placeholders cannot be confirmed by
	// transcript text; the box state alone decides it.
	t.verifiable = len(t.want) > 0
	return t
}

// Verifiable reports whether transcript text matching can confirm this prompt.
func (t *transcript) Verifiable() bool { return t.verifiable }

// setPath records a later-discovered transcript path. For a brand-new
// conversation Claude Code may create the jsonl and flush its whole startup
// batch (including the submitted user row near the top, behind megabytes of
// attachment/api-blob rows) before the confirmer first globs the path. Anchoring
// at the current end then skipped the prompt forever and produced a false
// mismatch after the full grace (live fae88a0a/111dc40e/2065b3ae/1f79a1af and
// the isolated 9fb98637 run: target row at offset ~636, end anchor ~162 KB).
// Scan from the head instead; the submission time bound in isPrompt keeps an
// older same-wording row of a resumed conversation from counting.
func (t *transcript) setPath(path string) {
	if path == "" || t.path != "" {
		return
	}
	t.path = path
	t.off = 0
	t.isKnown = true
}

// markPasted records the paste instant used to bound a head scan.
func (t *transcript) markPasted(now time.Time) { t.since = now }

func (t *transcript) known() bool { return t.isKnown }

// seen reports whether the prompt already appeared, caching the result.
func (t *transcript) seen() bool {
	if t.hasSeen {
		return true
	}
	if !t.isKnown || t.path == "" {
		return false
	}
	f, err := os.Open(t.path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false
	}
	if st.Size() < t.off {
		// The transcript was rewritten; what follows is not our paste.
		t.isKnown = false
		return false
	}
	if st.Size() == t.off {
		return false
	}
	buf := make([]byte, st.Size()-t.off)
	_, _ = f.ReadAt(buf, t.off)
	t.off += int64(len(buf))
	lines := bytes.Split(append(t.rest, buf...), []byte("\n"))
	t.rest = append([]byte(nil), lines[len(lines)-1]...)
	for _, line := range lines[:len(lines)-1] {
		if t.isPrompt(line) {
			t.hasSeen = true
			return true
		}
	}
	return false
}

// isPrompt reports whether one complete transcript line is the pasted prompt.
func (t *transcript) isPrompt(line []byte) bool {
	if len(t.want) == 0 {
		return false
	}
	var e struct {
		Type      string          `json:"type"`
		Timestamp json.RawMessage `json:"timestamp"`
		Operation string          `json:"operation"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Content json.RawMessage `json:"content"` // queue-operation puts content here
	}
	if json.Unmarshal(line, &e) != nil {
		return false
	}
	if !t.withinSince(e.Timestamp) {
		return false
	}
	var text string
	switch e.Type {
	case "user":
		text = userText(e.Message.Content)
	case "queue-operation":
		if e.Operation != "enqueue" {
			return false
		}
		_ = json.Unmarshal(e.Content, &text)
	default:
		return false
	}
	// A long paste is wrapped in <pasted_content>; keep its inner words.
	text = pastedBlock.ReplaceAllString(text, "$1")
	got := normalizedPrefix(text)
	if len(got) == 0 {
		return false
	}
	k := min(len(t.want), promptWords)
	return len(got) >= k && string(got[:k]) == string(t.want[:k])
}

// withinSince reports whether a persisted row may be this submission. A zero
// since disables the bound (the offset-only watch and direct unit fixtures).
// When set, rows older than the paste instant minus a skew tolerance are from
// an earlier turn; rows with no parseable timestamp are accepted so a clock or
// shape change cannot reintroduce a false negative.
func (t *transcript) withinSince(raw json.RawMessage) bool {
	if t.since.IsZero() || len(raw) == 0 {
		return true
	}
	var at time.Time
	if err := json.Unmarshal(raw, &at); err != nil {
		return true
	}
	return !at.Before(t.since.Add(-scanTimeSkew))
}

// userText extracts text from a user message content: a plain string or the
// text blocks of a content array.
func userText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, blk := range blocks {
		if blk.Type == "text" {
			b.WriteString(blk.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// normalizedPrefix removes XML-ish tags (Claude strips context-tag attributes on
// persist), decodes entities, collapses whitespace and keeps the first
// promptWords runes. Tag removal is what makes the pasted source and the stored
// transcript compare equal for scheduled/direction prompts whose leading
// <persona-context …> is normalized to a bare tag.
func normalizedPrefix(s string) []rune {
	s = anyTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	r := []rune(strings.Join(strings.Fields(s), ""))
	if len(r) > promptWords {
		r = r[:promptWords]
	}
	return r
}
