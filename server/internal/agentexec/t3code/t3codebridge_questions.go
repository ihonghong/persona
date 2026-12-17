package t3code

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/agentjson"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// What a T3 Code thread waits on (docs/integrations/engines.md "T3 Code"). A run that asks (Claude Code's
// AskUserQuestion, Codex's request_user_input) or wants an approval keeps running in T3 Code: only the thread's read
// says it waits, with pendingRequestCount, which is how T3 Code's own command line tells. The bridge reads that count
// for live threads, so such a thread shows as Needs you rather than as working.
//
// t3_pending_request lists, reads and answers a thread's questions (never its approvals), and each question becomes a
// card on the phone. T3 Code lists and reads them for the bridge's own session in a thread of any mode, but takes an
// answer (and t3_thread_interrupt, a stop) only from a caller whose mode ceiling covers the thread's mode. The session
// the bridge issues is held to approval-required, so in a thread in a broader mode (full access, T3 Code's default,
// auto, auto-accept-edits) the card's answer goes with a full-access session signed in for that answer and revoked
// after it (withFullAccess, t3codebridge_pictures.go). An answer T3 Code did not take asks again on a new card, once;
// after that, or when the full-access sign-in fails, the question is left to T3 Code: the thread stays Needs you with
// its question in the chat.

var (
	// t3codePendingProbeMost is the most live threads one refresh reads for what they wait on.
	t3codePendingProbeMost = 30
	// t3codeAskRetry is the wait before asking again after a card could not be raised (no hub, a read that failed).
	t3codeAskRetry = 5 * time.Second
	// t3codeFullAccessRetry is how long, after a full-access sign-in failed, the questions of threads above the
	// bridge's ceiling are left to T3 Code without a card, which no answer could leave.
	t3codeFullAccessRetry = 10 * time.Minute
)

// t3codeAnswerTries is how many answers a question's cards take: an answer T3 Code did not take asks again on a new
// card until then.
const t3codeAnswerTries = 2

// t3codeAsk is a card raised, or to raise, for a question a thread waits on.
type t3codeAsk struct {
	threadID  string
	requestID string
	cancel    context.CancelFunc
	retryAt   time.Time
	failed    int // answers T3 Code did not take: each asks again on a card of a new id (cardID)
}

// t3codeLive reports whether a thread's status is that of a run going on (one that may wait on the user).
func t3codeLive(status string) bool {
	switch status {
	case "preparing", "queued", "starting", "running", "waiting":
		return true
	}
	return false
}

// t3codeWithinCeiling reports whether T3 Code takes an answer, stop or steer in a thread in runtimeMode from the
// bridge's own session: only at approval-required, that session's ceiling. An unknown mode counts as above it.
func t3codeWithinCeiling(runtimeMode string) bool { return runtimeMode == "approval-required" }

// t3codeEscalationDenied reports whether err is T3 Code refusing a caller whose mode ceiling is below the thread's.
func t3codeEscalationDenied(err error) bool {
	var te *t3codeToolError
	return errors.As(err, &te) && strings.HasSuffix(te.Code, "_escalation_denied")
}

// actOnThread calls tool, which acts on the thread threadID, with the bridge's own session when T3 Code takes it from
// that session: when the thread's mode, as last listed, is within its ceiling, and T3 Code does not refuse it as above
// (the mode changed since). Otherwise it calls it with a full-access session signed in for it (what names it) and
// revoked after; a sign-in that fails is a *t3codeSignInError. Reads never come here: the bridge's session reads a
// thread of any mode.
func (b *t3codeBridge) actOnThread(ctx context.Context, threadID, what, tool string, args agentjson.Object, out any) error {
	b.mu.Lock()
	mode := b.threads[threadID].RuntimeMode
	b.mu.Unlock()
	return b.actInMode(ctx, mode, what, tool, args, out)
}

// actInMode is actOnThread for a thread whose runtime mode is known to be mode ("": not known, as above the ceiling).
func (b *t3codeBridge) actInMode(ctx context.Context, mode, what, tool string, args agentjson.Object, out any) error {
	if t3codeWithinCeiling(mode) {
		if err := b.mcp.call(ctx, tool, args, out); !t3codeEscalationDenied(err) {
			return err
		}
	}
	return b.withFullAccess(ctx, what, func(m *t3codeMCP) error { return m.call(ctx, tool, args, out) })
}

// fullAccessDown reports whether a full-access sign-in failed less than t3codeFullAccessRetry ago.
func (b *t3codeBridge) fullAccessDown() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return time.Now().Before(b.fullAccessDownUntil)
}

// readPending reads how many approvals and questions each live thread waits on into its pending. A thread whose read
// fails keeps pending nil, as does one past t3codePendingProbeMost.
func (b *t3codeBridge) readPending(ctx context.Context, threads []t3codeThreadListed) {
	probed := 0
	for i := range threads {
		if !t3codeLive(threads[i].Status) || probed >= t3codePendingProbeMost {
			continue
		}
		probed++
		var res struct {
			Thread struct {
				PendingRequestCount *int `json:"pendingRequestCount"`
			} `json:"thread"`
		}
		if err := b.mcp.call(ctx, "t3_thread_read", agentjson.Object{"threadId": threads[i].ThreadID, "limit": 1, "runLimit": 1}, &res); err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		threads[i].pending = res.Thread.PendingRequestCount
	}
}

// syncQuestions raises a card for each question a thread waits on and withdraws the cards of questions that wait no
// more (answered in T3 Code, or the run ended). The cards of a live thread whose count could not be read, or whose
// questions could not be listed, stay. While a full-access sign-in is down, a thread above the bridge's ceiling gets no
// new card.
func (b *t3codeBridge) syncQuestions(ctx context.Context, threads []t3codeThreadListed) {
	waiting := map[string]bool{} // ask keys whose questions still wait
	keep := map[string]bool{}    // threads whose cards stay as they are
	for _, th := range threads {
		if th.pending == nil {
			if t3codeLive(th.Status) {
				keep[th.ThreadID] = true
			}
			continue
		}
		if *th.pending == 0 {
			continue
		}
		raise := t3codeWithinCeiling(th.RuntimeMode) || !b.fullAccessDown() // else no new card: none could be answered
		var res struct {
			RequestIDs []string `json:"requestIds"`
		}
		if err := b.mcp.call(ctx, "t3_pending_request", agentjson.Object{"action": "list", "threadId": th.ThreadID}, &res); err != nil {
			keep[th.ThreadID] = true
			continue
		}
		for _, id := range res.RequestIDs {
			if id = strings.TrimSpace(id); id != "" {
				waiting[th.ThreadID+"/"+id] = true
				if raise {
					b.askQuestion(ctx, th.ThreadID, id)
				}
			}
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, a := range b.asks {
		if waiting[key] || keep[a.threadID] {
			continue
		}
		if a.cancel != nil {
			a.cancel()
		}
		delete(b.asks, key)
	}
}

// t3codeAskID is the card id of a thread's question: the same for the same question, so asking again after the bridge
// or the node restarts keeps the card the phone has.
func t3codeAskID(threadID, requestID string) string {
	sum := sha256.Sum256([]byte(threadID + "/" + requestID))
	return "t3code_" + hex.EncodeToString(sum[:8])
}

// cardID is the id of a's card: t3codeAskID, and after answers T3 Code did not take, an id of its own for each, since
// the hub answers a card asked again under an id it has answered with that answer.
func (a *t3codeAsk) cardID() string {
	if a.failed == 0 {
		return t3codeAskID(a.threadID, a.requestID)
	}
	return t3codeAskID(a.threadID, a.requestID+"#"+strconv.Itoa(a.failed))
}

// askQuestion raises the card of a question threadID waits on, unless it is up already, and answers the question in
// T3 Code with what the phone answered (answerQuestion). A card handed back to the computer leaves the question to T3
// Code.
func (b *t3codeBridge) askQuestion(ctx context.Context, threadID, requestID string) {
	key := threadID + "/" + requestID
	b.mu.Lock()
	a := b.asks[key]
	due := a == nil || (!a.retryAt.IsZero() && time.Now().After(a.retryAt))
	if a == nil {
		a = &t3codeAsk{threadID: threadID, requestID: requestID}
		b.asks[key] = a
	}
	if due {
		a.retryAt = time.Time{}
	}
	b.mu.Unlock()
	if !due {
		return
	}
	retry := func() {
		b.mu.Lock()
		if cur := b.asks[key]; cur == a {
			a.retryAt = time.Now().Add(t3codeAskRetry)
		}
		b.mu.Unlock()
	}
	var q struct {
		Questions []t3codeQuestion `json:"questions"`
	}
	if err := b.mcp.call(ctx, "t3_pending_request", agentjson.Object{"action": "read", "threadId": threadID, "requestId": requestID}, &q); err != nil {
		retry()
		return
	}
	ix := t3codeInteraction(b.sessionOf(threadID), q.Questions)
	if ix == nil {
		return // nothing a card can ask: left to T3 Code
	}
	askCtx, cancel := context.WithCancel(ctx)
	b.mu.Lock()
	if b.asks[key] != a { // withdrawn meanwhile
		b.mu.Unlock()
		cancel()
		return
	}
	ix.ID = a.cardID()
	a.cancel = cancel
	b.mu.Unlock()
	go func() {
		defer cancel()
		var res proto.Resolution
		err := b.peer.Call(askCtx, "interaction.create", agentjson.Object{"interaction": ix}, &res)
		if askCtx.Err() != nil {
			if ctx.Err() == nil { // the question waits no more: take the card back
				_ = b.peer.Notify("interaction.cancel", agentjson.Object{"id": ix.ID})
			}
			return
		}
		if err != nil {
			retry()
			return
		}
		if res.Dismiss || res.Cancel {
			return
		}
		answers := t3codeAnswers(q.Questions, res.Answers)
		if len(answers) == 0 {
			return
		}
		b.answerQuestion(ctx, a, answers)
	}()
}

// answerQuestion answers a's question in T3 Code (actOnThread: a thread above the bridge's ceiling with a full-access
// session signed in for the answer). An answer T3 Code did not take asks again on a new card while a's cards have
// answers left (t3codeAnswerTries); after that, or when the sign-in failed, the question is left to T3 Code, and after
// a failed sign-in so are those of other threads above the ceiling for t3codeFullAccessRetry. Either way the thread
// stays Needs you, its question in the chat.
func (b *t3codeBridge) answerQuestion(ctx context.Context, a *t3codeAsk, answers agentjson.Object) {
	err := b.actOnThread(ctx, a.threadID, "answer", "t3_pending_request", agentjson.Object{"action": "respond",
		"threadId": a.threadID, "requestId": a.requestID, "answers": answers}, nil)
	if err == nil {
		b.wakeSoon()
		return
	}
	if ctx.Err() != nil {
		return
	}
	var signIn *t3codeSignInError
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case errors.As(err, &signIn):
		b.fullAccessDownUntil = time.Now().Add(t3codeFullAccessRetry)
		b.logf("t3code bridge: answering a question of thread %s: %v (its questions are left to T3 Code)", a.threadID, err)
	case a.failed+1 >= t3codeAnswerTries || t3codeEscalationDenied(err):
		b.logf("t3code bridge: answering a question of thread %s: %v (left to T3 Code)", a.threadID, err)
	default:
		b.logf("t3code bridge: answering a question of thread %s: %v (asking again)", a.threadID, err)
		if b.asks[a.threadID+"/"+a.requestID] == a {
			a.failed++
			a.cancel, a.retryAt = nil, time.Now()
			b.wakeSoon()
		}
	}
}

// text is what a question asks: its question, else its header, else its id. A card's answers are keyed by it.
func (q t3codeQuestion) text() string {
	return agentutil.FirstNonEmpty(strings.TrimSpace(q.Question), strings.TrimSpace(q.Header), q.ID)
}

// optionValue is what T3 Code takes for the option labelled label: its value, else its label.
func (q t3codeQuestion) optionValue(label string) (string, bool) {
	label = strings.TrimSpace(label)
	for _, o := range q.Options {
		if strings.TrimSpace(o.Label) == label && label != "" {
			return agentutil.FirstNonEmpty(o.Value, o.Label), true
		}
	}
	return "", false
}

// t3codeInteraction is the card of a request's questions, nil when there is none to ask.
func t3codeInteraction(sessionID string, questions []t3codeQuestion) *proto.Interaction {
	ix := &proto.Interaction{SessionID: sessionID, Kind: proto.IxQuestion}
	for _, q := range questions {
		if q.text() == "" {
			continue
		}
		pq := proto.Question{Question: q.text(), MultiSelect: q.MultiSelect}
		if h := strings.TrimSpace(q.Header); h != pq.Question {
			pq.Header = h
		}
		for _, o := range q.Options {
			if l := strings.TrimSpace(o.Label); l != "" {
				// The preview as given, as the hook's card carries it: its lines and indentation are a mockup's columns.
				pq.Options = append(pq.Options, proto.QuestionOption{Label: l, Description: strings.TrimSpace(o.Description), Preview: o.Preview})
			}
		}
		ix.Questions = append(ix.Questions, pq)
	}
	if len(ix.Questions) == 0 {
		return nil
	}
	return ix
}

// t3codeAnswers is a card's answers (question text → option label, a multi-select's labels joined with ", ", or what
// the user typed) as T3 Code takes them: question id → an option's value (a list for a multi-select) or the typed
// text. Typed text is left out for a question that takes only its options, so T3 Code says what is missing.
func t3codeAnswers(questions []t3codeQuestion, answers map[string]string) agentjson.Object {
	out := agentjson.Object{}
	for _, q := range questions {
		a, ok := answers[q.text()]
		if a = strings.TrimSpace(a); !ok || a == "" || q.ID == "" {
			continue
		}
		if v, ok := q.optionValue(a); ok {
			if q.MultiSelect {
				out[q.ID] = []string{v}
			} else {
				out[q.ID] = v
			}
			continue
		}
		if q.MultiSelect {
			var values []string
			for _, part := range strings.Split(a, ", ") {
				v, ok := q.optionValue(part)
				if !ok {
					values = nil
					break
				}
				values = append(values, v)
			}
			if len(values) > 0 {
				out[q.ID] = values
				continue
			}
		}
		if q.AllowCustomAnswer == nil || *q.AllowCustomAnswer {
			out[q.ID] = a
		}
	}
	return out
}
