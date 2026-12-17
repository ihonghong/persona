package inboxcontext

import (
	"encoding/json"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	// SettledReplied indicates the owner answered the item in the source conversation.
	SettledReplied = "replied"
	// SettledOver indicates the matter is over for another reason.
	SettledOver = "over"
	// SettledCommitted indicates the owner took on follow-up work.
	SettledCommitted = "committed"
	// RecalledMessageText is how the Lark plugin writes a recalled message: it says nothing.
	RecalledMessageText = "(撤回了一条消息)" // i18n-ignore: the connector's own words, matched, never shown
)

var contextIDsRe = lazyre.New(`\(id=([^,()\s]+)`)

// SettleMessage is one message decoded from a connector group tool response.
type SettleMessage struct {
	id      string
	pos     string
	at      string
	sender  string
	text    string
	replyTo string
	thread  string
	mine    bool
}

type rawSettleMessage struct {
	ID      string `json:"id"`
	Pos     string `json:"pos"`
	At      string `json:"at"`
	Sender  string `json:"sender"`
	Text    string `json:"text"`
	ReplyTo string `json:"reply_to"`
	Thread  string `json:"thread"`
	Mine    bool   `json:"mine"`
}

// NewSettleMessage constructs a SettleMessage for verdict evaluation.
func NewSettleMessage(id, pos, at, sender, text, replyTo, thread string, mine bool) SettleMessage {
	return SettleMessage{id: id, pos: pos, at: at, sender: sender, text: text, replyTo: replyTo, thread: thread, mine: mine}
}

func (m SettleMessage) ID() string      { return m.id }
func (m SettleMessage) Pos() string     { return m.pos }
func (m SettleMessage) At() string      { return m.at }
func (m SettleMessage) Sender() string  { return m.sender }
func (m SettleMessage) Text() string    { return m.text }
func (m SettleMessage) ReplyTo() string { return m.replyTo }
func (m SettleMessage) Thread() string  { return m.thread }
func (m SettleMessage) Mine() bool      { return m.mine }

// ParseSettleMessages reads as many whole messages from a group tool's JSON answer as fit
// before any hub 8 KB truncation.
func ParseSettleMessages(result string) []SettleMessage {
	dec := json.NewDecoder(strings.NewReader(result))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var out []SettleMessage
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return out
		}
		if key != "messages" {
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return out
			}
			continue
		}
		if t, err := dec.Token(); err != nil || t != json.Delim('[') {
			return out
		}
		for dec.More() {
			var m rawSettleMessage
			if dec.Decode(&m) != nil {
				return out
			}
			out = append(out, SettleMessage{
				id: m.ID, pos: m.Pos, at: m.At, sender: m.Sender,
				text: m.Text, replyTo: m.ReplyTo, thread: m.Thread, mine: m.Mine,
			})
		}
		return out
	}
	return out
}

// PositionAfter reports whether decimal message position a comes strictly after b; returns false
// when either is not a decimal integer.
func PositionAfter(a, b string) bool {
	x, ok1 := new(big.Int).SetString(a, 10)
	y, ok2 := new(big.Int).SetString(b, 10)
	return ok1 && ok2 && x.Cmp(y) > 0
}

// ExtractLastContextID returns the newest message id named in an event's context ("… (id=<id>…)").
func ExtractLastContextID(contextText string) string {
	matches := contextIDsRe.FindAllStringSubmatch(contextText, -1)
	if len(matches) == 0 {
		return ""
	}
	return strings.TrimSpace(matches[len(matches)-1][1])
}

// SettleFloor returns the position after which messages count as settlement evidence.
func SettleFloor(settledOf, last string) string {
	if PositionAfter(settledOf, last) {
		return settledOf
	}
	return last
}

// EvalSettleVerdict decides from messages after the event's newest position what can be determined
// without a model, returning how ("replied" or ""), the owner's reply position, and the newest later
// message position.
func EvalSettleVerdict(anchor, contextText, last, start, settledOf string, group bool, others []string, msgs []SettleMessage) (how, at, newest string) {
	ours, later := settleLater(anchor, contextText, last, start, settledOf, msgs)
	if len(later) == 0 {
		return "", "", ""
	}
	newest = later[len(later)-1].pos
	for _, m := range later {
		if !m.mine {
			continue
		}
		targeted := ours[m.replyTo] || m.thread != "" && ours[m.thread]
		between := slices.ContainsFunc(others, func(o string) bool { return PositionAfter(o, last) && PositionAfter(m.pos, o) })
		if targeted || !group && !between {
			how, at = SettledReplied, m.pos
		}
	}
	return how, at, newest
}

// settleLater splits msgs around an event: ours are the ids of the event's own messages (its anchor, the ids its
// context names, else the other side's messages from its start up to last), later the messages after its settle floor
// but the owner's recalls.
func settleLater(anchor, contextText, last, start, settledOf string, msgs []SettleMessage) (ours map[string]bool, later []SettleMessage) {
	ours = map[string]bool{anchor: true}
	for _, m := range contextIDsRe.FindAllStringSubmatch(contextText, -1) {
		ours[m[1]] = true
	}
	named := len(ours) > 1
	floor := SettleFloor(settledOf, last)
	for _, m := range msgs {
		switch {
		case PositionAfter(m.pos, floor):
			if !m.mine || m.text != RecalledMessageText {
				later = append(later, m)
			}
		case PositionAfter(m.pos, last):
		case !named && !m.mine && (start == "" || !PositionAfter(start, m.pos)):
			ours[m.id] = true
		}
	}
	return ours, later
}

// SettleConcernsOwner says whether what came after an event (past its settle floor, and past seen, the newest position
// the model was last asked about; "" none) concerns the owner, so that a recheck asks the model whether the event is
// over: in a direct chat any such message; in a group the owner's own, one from whoever wrote the event's messages, one
// that replies to or sits in the thread of them or of the owner's messages (following a chain of replies), one named
// finds the owner's name in, or one no grouping model read: read says whether one read the message at a position (nil:
// none reads this group's batches), and a message it did not read counts, since it would not see a third party close
// the event. Anything else is the group's own talk: the event keeps its grade and no model is asked.
func SettleConcernsOwner(anchor, contextText, last, start, settledOf, seen string, group bool, read func(pos string) bool, msgs []SettleMessage, named func(string) bool) bool {
	ours, later := settleLater(anchor, contextText, last, start, settledOf, msgs)
	askers := map[string]bool{}
	for _, m := range msgs {
		switch {
		case m.mine:
			ours[m.id] = true
		case ours[m.id] && m.sender != "":
			askers[m.sender] = true
		}
	}
	for _, m := range later {
		targeted := ours[m.replyTo] || m.thread != "" && ours[m.thread]
		if targeted {
			ours[m.id] = true // a reply to a reply is in the same exchange
		}
		if seen != "" && !PositionAfter(m.pos, seen) {
			continue
		}
		if !group || read == nil || !read(m.pos) || m.mine || askers[m.sender] || targeted || named(m.text) {
			return true
		}
	}
	return false
}

// The notes the Lark plugin ends a context message with, the time a message starts with ("[MM-DD hh:mm] " from the
// plugin, an RFC 3339 one from lark-cli), and how they write the owner and an @ of the owner: matched, never shown.
var (
	contextNoteRe = lazyre.New(`\(id=([^,()\s]+)((?:,[^,()]*)*)\)\s*$`)
	replyNoteRe   = lazyre.New(`^\s*(?:回复|话题)\s+(\S+)$`) // i18n-ignore: the connector's own words, matched, never shown
	contextTimeRe = lazyre.New(`^\[(?:\d{2}-\d{2} \d{2}:\d{2}|\d{4}-\d{2}-\d{2}T[^\]\s]*)\] `)
)

const (
	ownerSender = "我"   // i18n-ignore: the connector's own words, matched, never shown
	atOwnerNote = "@了我" // i18n-ignore: the connector's own words, matched, never shown
	senderColon = "："   // i18n-ignore: the connector's own punctuation, matched, never shown
	senderParen = "（"   // i18n-ignore: the connector's own punctuation, matched, never shown
)

// SettleToolUnsupported says an error shows a connector has no group.tool / messages_around to read a conversation.
func SettleToolUnsupported(err error) bool {
	if err == nil {
		return false
	}
	if callerror.Unsupported(err) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "does not relate batches") || strings.Contains(msg, "no group")
}

// KnownReadError is a source read code this build has words for; any other (a newer hub's) is ReadFailed, so no raw
// i18n key shows.
func KnownReadError(code string) string {
	switch code {
	case assistantwire.ReadTimeout, assistantwire.ReadRateLimited, assistantwire.ReadLoginRefused, assistantwire.ReadFailed:
		return code
	}
	return assistantwire.ReadFailed
}

// AddressesOwner says whether a message with a line in fresh (lines of contextText new since the item was last sorted)
// is aimed at the owner by the conversation's own notes: it replies to, or sits in the topic of, a message the owner
// wrote in contextText or one in a chain of replies under such a message (the Lark plugin's "(id=…, 回复 …, 话题 …)" at
// the end of a message, which may span lines; the owner's messages are the ones whose sender is 我), or its sender's
// note says it @s the owner (我 in "（@了我）", before the plugin's "：" or lark-cli's ": "). Inside a message, a line
// that starts with a time of its own (a pasted log, a forwarded message) is read for a sender too: a wrong guess there
// asks the model once more, never less.
func AddressesOwner(contextText, fresh string) bool {
	if strings.TrimSpace(fresh) == "" {
		return false
	}
	isFresh := map[string]bool{}
	for _, line := range strings.Split(fresh, "\n") {
		isFresh[line] = true
	}
	ours := map[string]bool{} // the owner's messages and the replies chained under them
	for _, msg := range contextMessages(contextText) {
		id, targets := contextNote(msg[len(msg)-1])
		isNew := slices.ContainsFunc(msg, func(line string) bool { return isFresh[line] })
		targeted := slices.ContainsFunc(targets, func(t string) bool { return ours[t] })
		atOwner, own := false, false
		for i, line := range msg {
			if i == 0 || contextTimeRe.MatchString(line) {
				atOwner, own = atOwner || strings.Contains(contextSender(line), atOwnerNote), own || ownLine(line)
			}
		}
		if isNew && (targeted || atOwner) {
			return true
		}
		if id != "" && (targeted || own) {
			ours[id] = true
		}
	}
	return false
}

// contextMessages is contextText's messages, each its lines that say something. Where the Lark plugin's notes are, a
// message runs to the line its "(id=…)" note ends, whatever its other lines start with: it may quote a log or forward
// messages with times of their own, or be written the plugin's older way, with no time in front. Elsewhere a line that
// starts with a time starts a message, and a line without one goes on the message before it when that one started
// with a time (else it is a message of its own).
func contextMessages(contextText string) [][]string {
	all := strings.Split(contextText, "\n")
	noted := slices.ContainsFunc(all, contextNoteRe.MatchString)
	var out [][]string
	open := false // the last message goes on: its note is still to come
	for _, line := range all {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if n := len(out); n > 0 && (open || !noted && !contextTimeRe.MatchString(line) && contextTimeRe.MatchString(out[n-1][0])) {
			out[n-1] = append(out[n-1], line)
		} else {
			out = append(out, []string{line})
		}
		open = noted && !contextNoteRe.MatchString(line)
	}
	return out
}

// contextSender is who a message's line says wrote it, with the notes after the name: what comes before the plugin's
// "：" or lark-cli's ": ", whichever comes first, its time left out. A bare ":" may be part of a name ("CI:Bot").
func contextSender(line string) string {
	rest := stripTime(line)
	end := strings.Index(rest, senderColon)
	if i := strings.Index(rest, ": "); i >= 0 && (end < 0 || i < end) {
		end = i
	}
	if end < 0 {
		return ""
	}
	return rest[:end]
}

// contextNote is a context line's own id and the messages its note says it replies to or sits in the topic of.
func contextNote(line string) (id string, targets []string) {
	m := contextNoteRe.FindStringSubmatch(line)
	if m == nil {
		return "", nil
	}
	for _, part := range strings.Split(m[2], ",") {
		if t := replyNoteRe.FindStringSubmatch(part); t != nil {
			targets = append(targets, t[1])
		}
	}
	return m[1], targets
}

// stripTime is a context line without its leading "[MM-DD hh:mm] " time.
func stripTime(line string) string {
	if strings.HasPrefix(line, "[") {
		if _, rest, ok := strings.Cut(line, "] "); ok {
			return rest
		}
	}
	return line
}

// ownLine says a context line is the owner's: its sender is 我, with or without a note in brackets after it.
func ownLine(line string) bool {
	rest, ok := strings.CutPrefix(stripTime(line), ownerSender)
	return ok && (strings.HasPrefix(rest, senderColon) || strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, senderParen) ||
		strings.HasPrefix(rest, "("))
}

// BuildSettlePromptLines converts messages strictly after floor (excluding owner recalls) into
// settle prompt lines, returning the newest later position and the owner's first later position.
func BuildSettlePromptLines(floor string, msgs []SettleMessage) (later []prompts.InboxSettledLine, newestPos, firstMinePos string) {
	for _, m := range msgs {
		if !PositionAfter(m.pos, floor) || m.mine && m.text == RecalledMessageText {
			continue
		}
		line := prompts.InboxSettledLine{Sender: m.sender, Text: m.text, Mine: m.mine, ReplyTo: m.replyTo, Thread: m.thread}
		if t, err := time.Parse(time.RFC3339, m.at); err == nil {
			line.At = t.Format("01-02 15:04")
		}
		later = append(later, line)
		newestPos = m.pos
		if m.mine && firstMinePos == "" {
			firstMinePos = m.pos
		}
	}
	return later, newestPos, firstMinePos
}

// MapSettledVerdict normalizes a model settle verdict against observed positions so "replied"
// and "committed" only apply when the owner actually wrote a later message.
func MapSettledVerdict(state, why, todo, firstMinePos, newestPos string) (how, outWhy, outTodo, at string) {
	switch {
	case state == SettledReplied && firstMinePos != "":
		return SettledReplied, why, "", firstMinePos
	case state == SettledReplied || state == SettledOver:
		return SettledOver, why, "", newestPos
	case state == SettledCommitted && firstMinePos != "":
		return SettledCommitted, why, todo, firstMinePos
	default:
		return "", "", "", ""
	}
}

// SelectSettleBatch prunes stale settleAsked/settleSeen keys, collects due candidates, sorts by oldest asked
// then newest updated, caps to limit, and stamps settleAsked with now.
func SelectSettleBatch[I any](
	items map[string]I,
	settleAsked map[string]time.Time,
	settleSeen map[string]string,
	now time.Time,
	every time.Duration,
	limit int,
	idOf func(I) string,
	openOf func(I) bool,
	updatedOf func(I) time.Time,
	isCandidate func(I) bool,
	isDueEvidence func(I) bool,
) []I {
	for id := range settleAsked {
		it, ok := items[id]
		if !ok || !isCandidate(it) {
			delete(settleAsked, id)
		}
	}
	for id := range settleSeen {
		it, ok := items[id]
		if !ok || !openOf(it) {
			delete(settleSeen, id)
		}
	}
	var todo []I
	for _, it := range items {
		if isDueEvidence(it) && now.Sub(settleAsked[idOf(it)]) >= every {
			todo = append(todo, it)
		}
	}
	slices.SortFunc(todo, func(x, y I) int {
		if c := settleAsked[idOf(x)].Compare(settleAsked[idOf(y)]); c != 0 {
			return c
		}
		return updatedOf(y).Compare(updatedOf(x))
	})
	todo = todo[:min(len(todo), limit)]
	for _, it := range todo {
		settleAsked[idOf(it)] = now
	}
	return todo
}
