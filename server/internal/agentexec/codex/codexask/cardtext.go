package codexask

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// AskMaxAge bounds how old an async question may be before it is not brought
// back (a restarted node rereads the rollout).
const AskMaxAge = 12 * time.Hour

// TailMax is how much of a rollout's end the first read takes.
const TailMax = 8 << 20

// ApprovalCard is the permission card of an approval on screen: the command
// (or the edits, the permissions) asked about, Codex's reason, and what its
// "always" option would allow.
func ApprovalCard(session, agentKind, agentCwd, title string, d *screen.CodexApprovalDialog) proto.Interaction {
	tool, summary := "Bash", d.Command
	switch {
	case strings.Contains(d.Title, "edits"):
		tool, summary = "Edit", d.Detail
	case strings.Contains(d.Title, "permissions"):
		tool, summary = "权限", d.Detail
	case summary == "":
		tool, summary = "Codex", strings.TrimSpace(d.Title+"\n"+d.Detail)
	}
	input, _ := json.Marshal(ApprovalToolInput{Command: d.Command, Detail: d.Detail, Title: d.Title})
	return proto.Interaction{
		ID: "cxa_" + ShortHash(session+"\x00"+d.Rev), SessionID: session, SessionTitle: title, Cwd: agentCwd,
		Kind: proto.IxPermission, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(24 * time.Hour).UTC(),
		ToolName: tool, ToolInput: input, Summary: summary, Reason: d.Reason, AlwaysLabel: AlwaysLabel(d), Agent: agentKind,
	}
}

var startsWithRE = lazyre.New("start with `(.+)`")

// AlwaysLabel says in the app's words what the approval's "don't ask again"
// option allows, "" when it has none.
func AlwaysLabel(d *screen.CodexApprovalDialog) string {
	if o := d.Role(screen.RoleSession); o != nil {
		l := strings.ToLower(o.Label)
		switch {
		case strings.Contains(l, "these files"):
			return "本会话不再问这些文件"
		case strings.Contains(l, "host"):
			return "本会话都允许访问这个主机"
		case strings.Contains(l, "permissions"):
			return "本会话都给这些权限"
		}
		return "本会话不再问这个命令"
	}
	if o := d.Role(screen.RoleAlways); o != nil {
		if m := startsWithRE.FindStringSubmatch(o.Label); m != nil {
			return "以后不再问以 " + m[1] + " 开头的命令"
		}
		return "以后都允许访问这个主机"
	}
	return ""
}

// ShortHash is the stable 16-hex-char digest used in card ids.
func ShortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// DraftMessage tells the user a draft was left in the composer.
func DraftMessage(draft string) string {
	if r := []rune(draft); len(r) > 200 {
		draft = string(r[:200]) + "…"
	}
	return "电脑上 Codex 的输入框里有没发出去的内容：「" + draft + "」。这次什么都没输入，免得和它拼在一起：在电脑上发出去或清空后再答。"
}

var pastedRE = lazyre.New(`^\[Pasted Content \d+ chars\]$`)

// Pasted reports whether the composer draft shows the exact pasted text.
// firstPromptShown is the node's chip/tail-aware composer predicate, injected
// because it lives with the start-input screen rules.
func Pasted(draft, text string, firstPromptShown func(draft, prompt string) bool) bool {
	return pastedRE.MatchString(draft) || firstPromptShown(draft, text)
}

// ReplyQuestion is the subset of a rollout question the reply envelope needs.
type ReplyQuestion = replyQuestion

type replyQuestion struct {
	Index    int
	Question string
}

// ReplyAsk is the subset of a rollout ask the reply envelope needs. It mirrors
// transcript.CodexAsk's reply-relevant fields so the leaf stays free of the
// transcript package (which pulls internal/prompts).
type ReplyAsk = replyAsk

type replyAsk struct {
	CallID    string
	Questions []ReplyQuestion
}

// Reply is one answer in a reply envelope.
type Reply = reply

type reply struct {
	QuestionItemID string `json:"questionItemId"`
	Question       string `json:"question"`
	Answer         string `json:"answer"`
}

// QuestionItemID is how a reply names an async question: the JSON text of
// ["request_user_input_async", call, index].
func QuestionItemID(call string, index int) string {
	b, _ := json.Marshal([]any{"request_user_input_async", call, index})
	return string(b)
}

// ReplyMessage is the user message that answers async questions: one envelope
// on one line (a newline typed into the TUI would submit early), its JSON not
// HTML-escaped (the model reads it as is).
func ReplyMessage(replies []Reply) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(replies)
	return "<send_user_message_question_reply>" + strings.TrimSpace(b.String()) + "</send_user_message_question_reply>"
}

// ReplyText builds the reply envelope Codex's own clients send for an async
// question; an error when no question carries an answer.
func ReplyText(ask *ReplyAsk, r proto.Resolution) (string, error) {
	var replies []Reply
	for _, q := range ask.Questions {
		if a := strings.TrimSpace(r.Answers[q.Question]); a != "" {
			replies = append(replies, Reply{QuestionItemID: QuestionItemID(ask.CallID, q.Index), Question: q.Question, Answer: a})
		}
	}
	if len(replies) == 0 {
		return "", fmt.Errorf("没有回答任何一道题")
	}
	return ReplyMessage(replies), nil
}

// QueuedReply reports whether the screen names a queued user-message reply.
func QueuedReply(s screen.CodexScreen) bool {
	for _, q := range s.Queued {
		if strings.Contains(q, "send_user_message_question_reply") {
			return true
		}
	}
	return false
}

// AtoiKey parses a screen option key's leading integer.
func AtoiKey(k string) int {
	n := 0
	fmt.Sscan(k, &n)
	return n
}

// AnsweredSoFar marks a failure after some questions were answered: Codex has
// those, the rest wait on the computer. It mirrors the node's uncertain
// wrapping (delivered unknown) once at least one answer went in.
func AnsweredSoFar(done int, err error) error {
	if done == 0 {
		return err
	}
	return Uncertain(fmt.Errorf("前 %d 题已经答进去了，之后出了问题：%v。剩下的在电脑上答", done, err))
}

// MatchOption finds the option the answer names (Codex marks the recommended
// one with " (Recommended)").
func MatchOption(opts []screen.CodexOption, answer string) *screen.CodexOption {
	for i := range opts {
		l := opts[i].Label
		if strings.HasPrefix(strings.ToLower(l), "none of the above") {
			continue
		}
		if SameText(l, answer) || SameText(strings.TrimSuffix(l, " (Recommended)"), answer) {
			return &opts[i]
		}
	}
	return nil
}

// SameText compares texts as the terminal may have wrapped them.
func SameText(a, b string) bool {
	return strings.Join(strings.Fields(a), "") == strings.Join(strings.Fields(b), "")
}
