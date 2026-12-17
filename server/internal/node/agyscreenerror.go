package node

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// An error Antigravity shows only on its screen (#26936).
//
// Antigravity ends a turn at once on some errors the model service answers with (a quota: HTTP 429 "Individual quota
// reached", "Third-party quota reached"). The CLI shows the error on its screen and in its log, but the step that holds
// it never reaches transcript.jsonl: that step index is skipped. A pane session's turn then reads as one with no
// output at all: the hub's no_output, "No response returned" in the apps, a "continue" from its supervisor that fails
// the same way, and no usage-limit handling, which needs the error.
//
// So once such a turn has ended (its input is still the transcript's last step, the input is agyScreenErrorSettle old
// and the pane is idle or done), the pane's screen is read once for that input. The error is the block
//
//	⚠ <message>
//	Error ID: <conversation id>-<step index>
//
// whose conversation is this pane's and whose step index comes after the input's (at most agyScreenErrorGap after
// it): the last "Error ID" row on the screen, with the "⚠" row directly above it or above a few rows the message wrapped
// onto. It is kept as an ERROR_MESSAGE step at that index, which the pane's history and the turn's evidence read as
// they read an exported error step (mapAgySteps, summarizeAgyTurn). Anything else on the screen, or a read that fails
// agyScreenErrorTries times, leaves the turn as it was: nothing is guessed.
//
// Only the screen holds the error, so it is kept in memory; after a restart a turn still on the screen is read again.
// Reading the CLI log instead is left for later (#26936).

const (
	agyScreenErrorSettle = 5 * time.Second // how old an input is before its turn's screen is read
	agyScreenErrorGap    = 32              // how many steps after the input the error's index may be at most
	agyScreenErrorRows   = 40              // the screen rows read (agyScreenErrorFew when herdr cannot send them)
	agyScreenErrorFew    = 15
	agyScreenErrorWrap   = 3 // rows the message may wrap onto between "⚠" and "Error ID"
	agyScreenErrorTries  = 3
	agyScreenErrorsKept  = 8   // errors kept per conversation, the newest
	agyScreenErrorConvs  = 256 // conversations kept
)

var agyErrorIDRow = lazyre.New(`^Error ID: ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})-([0-9]+)$`)

// agyScreenErrorReadFn reads a pane's newest rows, lines joined as herdr unwrapped them. Tests replace it.
var agyScreenErrorReadFn = func(n *Node, ctx context.Context, pane string, rows int) (string, error) {
	return n.readPane(ctx, pane, "recent-unwrapped", rows)
}

// agyScreenErrors is what one conversation's screen showed: the errors read off it, and the input whose turn it was
// last read for.
type agyScreenErrors struct {
	steps   []agyStep // by seq, the newest agyScreenErrorsKept
	version int       // changes with steps: a history read before it is read again (agyPaneFiles.screen)
	input   int       // the input (its seq) the screen was read for
	tries   int       // reads of it that failed
	read    bool      // the screen was read for input: found or not, never again
}

// parseAgyScreenError finds the block above on text, a pane's screen, for conversation's turn whose input is at seq
// inputSeq: the step index it names and the message. ok is false for any other screen.
func parseAgyScreenError(text, conversation string, inputSeq int) (index int, message string, ok bool) {
	rows := strings.Split(screen.Plain(strings.ReplaceAll(text, "\r\n", "\n")), "\n")
	at := -1
	var m []string
	for i := len(rows) - 1; i >= 0 && at < 0; i-- {
		if m = agyErrorIDRow.FindStringSubmatch(strings.TrimSpace(rows[i])); m != nil {
			at = i
		}
	}
	if at < 1 || m[1] != conversation {
		return 0, "", false
	}
	index, err := strconv.Atoi(m[2])
	// the step's seq is its index + 1: after the input's, within agyScreenErrorGap of it
	if err != nil || index+1 <= inputSeq || index+1-inputSeq > agyScreenErrorGap {
		return 0, "", false
	}
	var parts []string
	for i := at - 1; i >= 0 && i >= at-1-agyScreenErrorWrap; i-- {
		row := strings.TrimSpace(rows[i])
		if row == "" {
			return 0, "", false
		}
		if rest, warned := strings.CutPrefix(row, "⚠"); warned {
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(rest, "️")))
			slices.Reverse(parts)
			if parts[0] == "" {
				return 0, "", false // the warning sign alone: not the block
			}
			return index, strings.Join(parts, " "), true
		}
		parts = append(parts, row)
	}
	return 0, "", false
}

// agyScreenErrorStep is the ERROR_MESSAGE step the screen showed at index for conversation's turn whose input was at
// inputAt. Its key and hashes depend on nothing that changes, so every read of the history gives its item one ID.
func agyScreenErrorStep(conversation string, index int, message string, inputAt time.Time) agyStep {
	step := *newAgyStep().SetIndex(&index).SetType("ERROR_MESSAGE").SetStatus("DONE").SetError(message).SetSeq(index + 1)
	if !inputAt.IsZero() {
		step.SetCreatedAt(inputAt.UTC().Format(time.RFC3339Nano)) // when it was shown is not known: its turn's input
	}
	step.SetKey(strconv.Itoa(step.Seq()) + "@" + agyDigest(conversation+"\nscreen error\n"+strconv.Itoa(index)))
	step.SetRendered(step.RenderedHash())
	return step
}

// agyReadScreenError reads pane's screen once for conversation's turn (agyScreenErrorDue) and keeps the error it shows.
// It answers whether one was kept.
func (n *Node) agyReadScreenError(id, pane, conversation, status string, turn agyTurnEvidence, complete bool, now time.Time) bool {
	return n.agyScreenErrorOf(pane, conversation, status, turn, complete, now, func() bool {
		return n.agyConversation(id, pane) == conversation
	})
}

// agyScreenErrorOf is agyReadScreenError's work; bound answers whether pane still shows conversation, before the screen
// is read and after: a pane that moved on in between is read again on a later pass.
func (n *Node) agyScreenErrorOf(pane, conversation, status string, turn agyTurnEvidence, complete bool, now time.Time, bound func() bool) bool {
	if !n.agyScreenErrorDue(pane, conversation, status, turn, complete, now) || !bound() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	text, err := agyScreenErrorReadFn(n, ctx, pane, agyScreenErrorRows)
	if errors.Is(err, herdr.ErrTruncated) {
		text, err = agyScreenErrorReadFn(n, ctx, pane, agyScreenErrorFew)
	}
	if err == nil && !bound() {
		return false
	}
	var step agyStep
	found := false
	if err == nil {
		if index, message, ok := parseAgyScreenError(text, conversation, turn.InputSeq()); ok {
			step, found = agyScreenErrorStep(conversation, index, message, turn.InputAt()), true
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	e := n.agyScreenErrorsLocked(conversation)
	if e.input != turn.InputSeq() {
		e.input, e.tries, e.read = turn.InputSeq(), 0, false
	}
	if err != nil {
		e.tries++
		e.read = e.tries >= agyScreenErrorTries
		return false
	}
	e.read = true
	if !found || slices.ContainsFunc(e.steps, func(s agyStep) bool { return s.Seq() == step.Seq() }) {
		return false
	}
	e.steps = append(e.steps, step)
	slices.SortFunc(e.steps, func(a, b agyStep) int { return a.Seq() - b.Seq() })
	if len(e.steps) > agyScreenErrorsKept {
		e.steps = slices.Delete(e.steps, 0, len(e.steps)-agyScreenErrorsKept)
	}
	e.version++
	return true
}

// agyScreenErrorDue: conversation's turn ended with nothing after its input, a while ago, and its screen has not been
// read for that input yet.
func (n *Node) agyScreenErrorDue(pane, conversation, status string, turn agyTurnEvidence, complete bool, now time.Time) bool {
	if pane == "" || !complete || status != proto.StatusIdle && status != proto.StatusDone || !uuidRe.MatchString(conversation) ||
		turn.InputSeq() == 0 || turn.LastSeq() != turn.InputSeq() || turn.TurnError() != "" || turn.InputAt().IsZero() ||
		now.Sub(turn.InputAt()) < agyScreenErrorSettle {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyScreenErrs == nil {
		return true
	}
	e, ok := n.agyScreenErrs.peek(conversation)
	if !ok {
		return true
	}
	if slices.ContainsFunc(e.steps, func(s agyStep) bool { return s.Seq() > turn.InputSeq() && s.Seq()-turn.InputSeq() <= agyScreenErrorGap }) {
		return false // already read: the turn's error is kept
	}
	return e.input != turn.InputSeq() || !e.read
}

func (n *Node) agyScreenErrorsLocked(conversation string) *agyScreenErrors {
	if n.agyScreenErrs == nil {
		n.agyScreenErrs = newLRU[string, *agyScreenErrors](agyScreenErrorConvs)
	}
	e, ok := n.agyScreenErrs.get(conversation)
	if !ok {
		e = &agyScreenErrors{}
		n.agyScreenErrs.put(conversation, e)
	}
	return e
}

// agyScreenErrorSteps are the errors kept for conversation, the caller's to keep, and their version.
func (n *Node) agyScreenErrorSteps(conversation string) ([]agyStep, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyScreenErrs == nil {
		return nil, 0
	}
	e, ok := n.agyScreenErrs.peek(conversation)
	if !ok {
		return nil, 0
	}
	return slices.Clone(e.steps), e.version
}

// withAgyScreenErrors puts screen errors among steps, a transcript's, at their indexes: one whose index the transcript
// holds a step at gives way to it.
func withAgyScreenErrors(steps, errs []agyStep) []agyStep {
	for _, e := range errs {
		at, found := slices.BinarySearchFunc(steps, e.Seq(), func(s agyStep, seq int) int { return s.Seq() - seq })
		if !found {
			steps = slices.Insert(steps, at, e)
		}
	}
	return steps
}

// agyTurnScreenError is turn with the error its screen showed (agyTurnEvidence.withScreenError), and the monotonic
// screen-error version for conversation, which a row's Rev adds so the apps read its history again.
func (n *Node) agyTurnScreenError(conversation string, turn agyTurnEvidence) (agyTurnEvidence, int64) {
	errs, version := n.agyScreenErrorSteps(conversation)
	for _, e := range errs {
		turn = turn.WithScreenError(e)
	}
	return turn, int64(version)
}
