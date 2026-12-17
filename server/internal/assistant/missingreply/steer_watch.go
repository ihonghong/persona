package missingreply

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// steerVerifyInterval / steerMaxVerify bound the post-Esc recovery watch. The
// hard cap mirrors the owner-turn cap: past it a turn that never settles gets
// the explicit retryable notice instead of an endless "thinking" state.
var (
	steerVerifyInterval = 5 * time.Second
	steerMaxVerify      = 30 * time.Minute
)

// steerWatchActive keeps at most one watcher per conversation across the
// several steer_timeout paths.
var steerWatchActive sync.Map // machine+"\x00"+sid -> struct{}

func acquireSteerWatch(machine, sid string) bool {
	_, loaded := steerWatchActive.LoadOrStore(machine+"\x00"+sid, struct{}{})
	return !loaded
}

func releaseSteerWatch(machine, sid string) { steerWatchActive.Delete(machine + "\x00" + sid) }

// steerSettled reports whether the session reached a rest state the
// transcript-based recovery can inspect.
func steerSettled(status string) bool {
	switch status {
	case "idle", "done", "interrupted", "offline":
		return true
	default:
		return false
	}
}

// steerExpired reports whether the bounded window elapsed.
func steerExpired(age time.Duration) bool { return age >= steerMaxVerify }

// boundOwnerInput is the owner input that was active when the Esc fired. It is
// read from the durable reply-input ledger at arm time and used to bind the
// notice to one turn (so two independent timeouts on different turns do not
// dedup to one notice) and to detect a newer owner input that arrived while the
// interrupt was in flight.
type boundOwnerInput struct {
	id string
	at time.Time
}

func (c *Component) boundSteerInput(ctx context.Context, machine, sid string, issuedAt time.Time) boundOwnerInput {
	st, ok := c.host.Store().(replyInputStore)
	if !ok {
		return boundOwnerInput{}
	}
	var input replyInput
	found, err := st.Setting(ctx, replyInputPrefix+machine+"/"+sid, &input)
	if err != nil || !found {
		return boundOwnerInput{}
	}
	// Only an input at/before the interrupt attempt belongs to the interrupted
	// turn; a later one already started a fresh turn and supersedes this watch.
	if !issuedAt.IsZero() && input.At.After(issuedAt) {
		return boundOwnerInput{}
	}
	return boundOwnerInput{id: input.ID, at: input.At}
}

// ownerInputNewer reports whether the ledger now holds an input after the bound
// turn's input (or after the interrupt issue time when no id was bound).
func (c *Component) ownerInputSuperseded(ctx context.Context, machine, sid string, bound boundOwnerInput, issuedAt time.Time) bool {
	st, ok := c.host.Store().(replyInputStore)
	if !ok {
		return false
	}
	var input replyInput
	found, err := st.Setting(ctx, replyInputPrefix+machine+"/"+sid, &input)
	if err != nil || !found {
		return false
	}
	if bound.id != "" {
		return input.ID != bound.id && input.At.After(bound.at)
	}
	return !issuedAt.IsZero() && input.At.After(issuedAt)
}

// WatchSteerTimeout arms the bounded recovery for an owner turn whose Esc steer
// timed out unsettled (steer_timeout, relay never written). issuedAt is when the
// interrupt attempt began, so an owner input arriving in the Esc window is
// recognized as a superseding turn rather than missed.
func (c *Component) WatchSteerTimeout(ctx context.Context, machine, sid string, issuedAt time.Time) {
	if machine == "" || sid == "" || !acquireSteerWatch(machine, sid) {
		return
	}
	defer releaseSteerWatch(machine, sid)
	if issuedAt.IsZero() {
		issuedAt = time.Now().UTC()
	}
	bound := c.boundSteerInput(ctx, machine, sid, issuedAt)
	if c.ownerInputSuperseded(ctx, machine, sid, bound, issuedAt) {
		return // an owner input already arrived in the Esc window: that turn owns the conversation
	}
	armed := time.Now().UTC()
	ticker := time.NewTicker(steerVerifyInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		age := time.Since(armed)
		sess, ok := c.host.Session(ctx, machine, sid)
		if !ok {
			if steerExpired(age) {
				c.writeSteerNotice(ctx, machine, sid, bound, issuedAt)
				return
			}
			continue
		}
		if c.ownerInputSuperseded(ctx, machine, sid, bound, issuedAt) {
			return
		}
		queued := c.host.QueuedFor(sid) > 0 || len(sess.Queued) > 0 || todoruntime.BackgroundRunning(sess)
		if steerExpired(age) {
			// R2-Q4: a turn still working with an empty queue at the cap must
			// still get the retry notice; Recover silently returns on a
			// working/stopped session otherwise.
			if !steerSettled(sess.Status) || Stopped(sess) {
				c.writeSteerNotice(ctx, machine, sid, bound, issuedAt)
				return
			}
			if queued {
				c.writeSteerNotice(ctx, machine, sid, bound, issuedAt)
				return
			}
		}
		if !steerSettled(sess.Status) {
			continue
		}
		if queued {
			// Relay/background work still owns the boundary; wait to the cap.
			if !steerExpired(age) {
				continue
			}
			c.writeSteerNotice(ctx, machine, sid, bound, issuedAt)
			return
		}
		// The Esc cancelled the owner turn: the ordinary recovery treats an
		// explicit stop as intentional and skips it (Stopped), and an
		// "interrupted" status likewise has no answer to recover. Leave one
		// retryable notice instead of a stuck thinking state. Other idle/done
		// settlements go through the transcript-based answer-again.
		if sess.Status == "interrupted" || Stopped(sess) {
			c.writeSteerNotice(ctx, machine, sid, bound, issuedAt)
			return
		}
		c.Recover(ctx, machine, sess)
		return
	}
}

// writeSteerNotice leaves the retryable failure line once. The id is bound to
// the interrupted owner input when known, so a later independent timeout on a
// new turn gets its own notice instead of being deduped against the first
// (#33624 R2-Q5).
func (c *Component) writeSteerNotice(ctx context.Context, machine, sid string, bound boundOwnerInput, issuedAt time.Time) {
	lang := c.host.Lang(ctx)
	turn := bound.id
	if turn == "" {
		at := bound.at
		if at.IsZero() {
			at = issuedAt // a missing ledger timestamp still identifies this interrupt turn, not year 1 (#33624 R3-P2)
		}
		turn = "turn-" + at.UTC().Format(time.RFC3339Nano)
	}
	id := "assistant-steer-timeout-" + fmt.Sprintf("%x", sha256.Sum256([]byte(machine+"\x00"+sid+"\x00"+turn)))
	text := i18n.T(lang, "rpc-errors.steer_timeout")
	_, _ = c.host.AppendFeedOnce(ctx, id, sid, assistantwire.FeedNotice, "",
		assistantwire.FeedNoticeBody{Text: text})
}
