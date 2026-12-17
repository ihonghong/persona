// Package a2ahop decides whether a cold A2A hop refusal can be cleared by a fresh turn the owner typed directly into
// an external Agent terminal. The transcript is evidence, not a model claim: every automated or routed input is
// refused, an item can clear the hop only once, and a read that cannot prove the human turn leaves the refusal in
// place. The package keeps the pure ordering and marking rules separate from the manager's RPC and lock handling.
//
//persona:layer application
package a2ahop

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// clockSkewAllowed is how much earlier a terminal's item timestamp may be than the hub's recorded delivery when
	// the delivery id is no longer visible in the transcript. Ordering by item index is preferred and needs no clock.
	clockSkewAllowed = 5 * time.Second
	// shortResetWindow bounds resets for text shorter than proto.SenderShortMinRunes, which sessions.senders cannot
	// match. A session may still recover from ordinary human instructions, but a loop cannot replay short unmarked
	// turns indefinitely.
	shortResetWindow = 10 * time.Minute
	shortResetMax    = 12
)

// FreshOwnerTurn returns the latest turn-opening user item's id, words and timestamp when it is a plausible local
// human instruction, is newer than the last A2A delivery, and has not already been consumed. items are in transcript
// order. lastDeliveryID is the client message id of the delivery that wrote the current hop; cutoff is its hub time
// and is used only when that id is not visible in the returned items.
func FreshOwnerTurn(items []proto.Item, lastDeliveryID string, cutoff time.Time, lastResetID string) (string, string, time.Time, bool) {
	start := latestTurnStart(items)
	if start < 0 || !localHumanItem(items[start]) {
		return "", "", time.Time{}, false
	}
	it := items[start]
	if it.ID == "" || it.ID == lastResetID {
		return "", "", time.Time{}, false
	}
	if lastDeliveryID != "" {
		if delivery := indexOfDelivery(items, lastDeliveryID); delivery >= 0 {
			if start <= delivery {
				return "", "", time.Time{}, false
			}
		} else if !afterCutoff(it, cutoff) {
			return "", "", time.Time{}, false
		}
	} else if !afterCutoff(it, cutoff) {
		return "", "", time.Time{}, false
	}
	return it.ID, strings.TrimSpace(it.Text), it.TS, true
}

// ReadItems returns the recent transcript items for the cold-path check.
type ReadItems func(context.Context) ([]proto.Item, error)

// ReadSenders runs the existing sender search for one line.
type ReadSenders func(context.Context, proto.SenderQuery) (proto.SendersResult, error)

// Verify performs the cold-path reads and proof for one over-limit session. It returns the consumed item id, whether
// the text was too short for a sender query, and whether the proof passed. Every error, timeout, incomplete sender
// scan or found sender fails closed.
func Verify(ctx context.Context, session string, readItems ReadItems, readSenders ReadSenders, lastDeliveryID string, cutoff time.Time, lastResetID string) (string, bool, bool) {
	readCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	items, err := readItems(readCtx)
	cancel()
	if err != nil {
		return "", false, false
	}
	itemID, text, itemAt, ok := FreshOwnerTurn(items, lastDeliveryID, cutoff, lastResetID)
	if !ok {
		return "", false, false
	}
	query, checkSender := proto.SenderQueryFor(itemID, itemAt, session, "", text)
	if checkSender && itemAt.IsZero() {
		return "", false, false
	}
	if !checkSender {
		return itemID, true, true
	}
	senderCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	found, err := readSenders(senderCtx, query)
	if err != nil || !found.Stats.Complete || len(found.Senders) != 0 {
		return "", false, false
	}
	return itemID, false, true
}

// latestTurnStart is the last item that begins a round rather than continuing one: a user input that is not a tool
// result (or tool-result attachment), or a wake/injected notice the system added. Queued user input is still a user
// item here; localHumanItem refuses it because it was absorbed into an already-running round. When a local user
// prompt carries trailing same-record images (e.g. text + screenshot), step back to the accompanying text block.
func latestTurnStart(items []proto.Item) int {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Wake || it.Injected != nil || it.Role == "user" && it.Kind != proto.KindToolResult && it.ToolUseID == "" {
			for i > 0 && isTrailingLocalUserImage(items[i]) && sameMultipartUserInput(items[i-1], items[i]) {
				i--
			}
			return i
		}
	}
	return -1
}

func isTrailingLocalUserImage(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindImage && it.ToolUseID == "" &&
		!it.Queued && !it.Wake && !it.Withdrawn && it.Injected == nil &&
		it.ClientMsgID == "" && it.From == "" && it.Botmux == nil && it.Task == nil
}

func sameMultipartUserInput(prev, cur proto.Item) bool {
	if prev.Role != "user" || prev.ToolUseID != "" || (prev.Kind != proto.KindText && prev.Kind != proto.KindImage) {
		return false
	}
	if prev.Queued != cur.Queued || prev.Wake != cur.Wake || prev.Withdrawn != cur.Withdrawn || prev.ClientMsgID != cur.ClientMsgID {
		return false
	}
	pp, cp := itemIDPrefix(prev.ID), itemIDPrefix(cur.ID)
	if pp != "" && cp != "" && pp != cp {
		return false
	}
	if cur.Seq > 0 || prev.Seq > 0 {
		return cur.Seq > 0 && cur.Seq == prev.Seq
	}
	return pp != "" && pp == cp && cur.ID != prev.ID
}

func itemIDPrefix(id string) string {
	if i := strings.LastIndexByte(id, '#'); i > 0 {
		return id[:i]
	}
	return ""
}

func localHumanItem(it proto.Item) bool {
	if it.Role != "user" || it.Kind != proto.KindText || it.Queued || it.Wake || it.Withdrawn || it.Injected != nil ||
		it.ClientMsgID != "" || it.From != "" || it.SupervisionUser || it.Botmux != nil || it.Task != nil ||
		it.NativeLoopID != "" || it.ModelSwitch != "" || it.Compact != nil || len(it.QuestionReplies) != 0 {
		return false
	}
	if it.Stored != nil && !it.Stored.Complete {
		return false
	}
	text := strings.TrimSpace(it.Text)
	if text == "" || source.NotOwnerWords(text) || source.IsPersonaTyped(text) || prompts.IsSideConversation(text) ||
		prompts.UserAuthoredContext(text) || prompts.RelayMessageID(text) != "" || prompts.ItemSource(it) != nil ||
		prompts.DeliveredSource(text) != nil {
		return false
	}
	return true
}

func indexOfDelivery(items []proto.Item, id string) int {
	for i, it := range items {
		if it.ClientMsgID == id || prompts.RelayMessageID(it.Text) == id {
			return i
		}
	}
	return -1
}

func afterCutoff(it proto.Item, cutoff time.Time) bool {
	if cutoff.IsZero() || it.TS.IsZero() {
		return false
	}
	return !it.TS.Before(cutoff.Add(-clockSkewAllowed))
}

// NextHop is the hop a message from → to would be, and whether it is an answer: the first message back to the
// conversation whose request from works on keeps the hop from works at. Every other message is one hop further from
// the user; an absent or expired entry starts at hop one.
func NextHop(previous int, at time.Time, from string, present bool, to string, now time.Time, memory time.Duration) (int, bool) {
	if !present || now.Sub(at) > memory {
		return 1, false
	}
	if from != "" && from == to {
		return previous, true
	}
	return previous + 1, false
}

// FormatWait names a positive wait for a refusal reason.
func FormatWait(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Second {
		d = time.Second
	}
	if d >= time.Minute {
		mins := int(d / time.Minute)
		secs := int((d % time.Minute) / time.Second)
		if secs == 0 {
			return fmt.Sprintf("%dm", mins)
		}
		return fmt.Sprintf("%dm%ds", mins, secs)
	}
	return fmt.Sprintf("%ds", int(d/time.Second))
}

// Ledger keeps the items already consumed for a session and the short-text allowance. It is guarded by the relay
// book's mutex; the manager checks the expected previous id again after its out-of-process reads.
type Ledger struct {
	consumed map[string]resetMark
	short    map[string][]time.Time
}

type resetMark struct {
	id string
	at time.Time
}

// Last returns the consumed item id for session while it is within ttl.
func (l *Ledger) Last(session string, now time.Time, ttl time.Duration) string {
	m, ok := l.consumed[session]
	if !ok {
		return ""
	}
	if now.Sub(m.at) > ttl {
		delete(l.consumed, session)
		return ""
	}
	return m.id
}

// Claim atomically consumes id for session when the previously observed id is still expected, id is new, and a short
// turn is inside its allowance. now is the manager's time.
func (l *Ledger) Claim(session, expected, id string, short bool, now time.Time) bool {
	if id == "" {
		return false
	}
	if l.consumed == nil {
		l.consumed = map[string]resetMark{}
	}
	if l.short == nil {
		l.short = map[string][]time.Time{}
	}
	if cur := l.consumed[session]; cur.id != expected || cur.id == id {
		return false
	}
	if short {
		kept := l.short[session][:0]
		for _, at := range l.short[session] {
			if now.Sub(at) < shortResetWindow {
				kept = append(kept, at)
			}
		}
		if len(kept) >= shortResetMax {
			l.short[session] = kept
			return false
		}
		l.short[session] = append(kept, now)
	}
	l.consumed[session] = resetMark{id: id, at: now}
	return true
}
