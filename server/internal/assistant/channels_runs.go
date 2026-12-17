package assistant

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The turns channels wait on (docs/extensions/channels.md "Message flow"): one copy for every channel. A message from a channel
// starts a run; the assistant follows the conversation (the hub sends on its items and the text it writes, like an
// open chat in the app), shows progress where the channel can (a card it changes, "typing"), and when the turn
// ends sends its answer back through the channel's sink. The rules are channel.Run's; what reaches the chat app is
// the sink's.

// channelSink is how a channel's runs reach its chat app.
type channelSink interface {
	// answer sends a run's answer and note (into its progress message when there is one). final: the run is over
	// (its messages are marked done); quiet: there is nothing to say (a held run whose background work ended); end:
	// how a final one ended. An error: it did not go out and may when tried again (the same run, the same refs).
	answer(ctx context.Context, r *channel.Run, answer, note string, took time.Duration, final, quiet bool, end channel.End) error
}

// channelProgress is a sink that shows a run's progress in a message it changes (the Feishu bot's card).
type channelProgress interface {
	progress(ctx context.Context, r *channel.Run, took time.Duration, steps []string, live string)
	// folded: o went into a later run; its progress message says so.
	folded(ctx context.Context, o *channel.Run, owner *chanLive)
}

// channelRecall is a sink that marks a message the owner recalled: one taken out of a run that answers others too
// (channel.Run.Unfold) loses its own marks (the reaction on it, its folded progress message).
type channelRecall interface {
	recalled(ctx context.Context, m channel.Folded)
}

// channelTyping is a sink that shows "typing" while a run goes on.
type channelTyping interface {
	typing(ctx context.Context, on bool)
}

// chanLive is a run's live state, in memory only.
type chanLive struct {
	mu       chanMutex // held while its progress is being written
	steps    []string
	live     string
	dirty    bool
	updated  time.Time
	checked  time.Time // the answer was last read (while the turn was not seen to end, or the message not found)
	notFound bool      // the last read did not find the message in the conversation yet
	queued   bool      // the located input was explicitly queued
	notified bool      // the channel has been told about the missing receipt
	finished bool
	done     chan struct{}
	// stoppedCard is the successfully interrupted progress message; under mu, so redelivered presses act once.
	stoppedCard string
	// checking is held by checkChannelRun: the watch loop and a turn's end may both check at once, and two checks
	// would send the same answer twice.
	checking      chanMutex
	heldBy        string    // under checking: the card checkChannelRun last logged as holding the run
	inFlightNoted bool      // under checking: the status/transcript contradiction was logged for this run
	failing       time.Time // its answer first failed to go out (answerAgain)
	// unsettled: the turn was first read as over without words at its end (its answer may not be written yet)
	unsettled time.Time
	// items are the turn's thinking, words and tool calls (for the Feishu bot's agent message).
	items []proto.Item
	// sink is the sink's own state of the run (the lark module's, larkHost.RunState), made on first use; under the
	// channels' lock. It may stop work of its own when the run is dropped (Abort) and forget a held run's turn
	// (NextTurn).
	sink any
	// from is the seq of the run's own message once found (0: not yet: queued behind another turn, or not in);
	// upTo the last item noted; looked when locateRun last read the conversation.
	from, upTo int
	looked     time.Time
	notes      turnread.Progress
}

// chanMutex is a mutex the watch loop can try without blocking.
type chanMutex chan struct{}

func newChanMutex() chanMutex { return make(chanMutex, 1) }
func (m chanMutex) Lock()     { m <- struct{}{} }
func (m chanMutex) Unlock()   { <-m }
func (m chanMutex) TryLock() bool {
	select {
	case m <- struct{}{}:
		return true
	default:
		return false
	}
}

var errChannelsUnread = errors.New("the channels' state could not be read")

// sinkFor is how channel id's runs reach it: nil when it has gone (a plugin uninstalled), an error when that can't be
// told now (the hub could not be asked).
func (s *Service) sinkFor(ctx context.Context, id string) (channelSink, error) {
	if id == channel.Feishu {
		return feishuSink{s}, nil
	}
	_, ok, err := s.pluginChannelNow(ctx, id)
	if err != nil || !ok {
		return nil, err
	}
	return extensionSink{s: s, id: id}, nil
}

// channelRuns are channel id's runs now (copies; "" is every channel's).
func (s *Service) channelRuns(id string) []channel.Run {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	s.loadChannelStateLocked(context.Background())
	var out []channel.Run
	for _, r := range c.st.Runs {
		if id == "" || r.Channel == id {
			out = append(out, *r)
		}
	}
	return out
}

// finishUnrelatedChannelRun ends a held run whose conversation now belongs to an ordinary user turn. Its original
// answer stands; no later answer or new quiet-ending card goes to the channel.
func (s *Service) finishUnrelatedChannelRun(id string) {
	r, _ := s.channelRunByID(id)
	if r == nil {
		return
	}
	s.finishChannelRun(r, &channel.Result{Quiet: true, End: channel.EndUnrelated})
}

// endHeldChannelRuns ends held runs on a conversation before an owner's own new message starts its turn. Channel
// messages fold their earlier runs before reaching this path, so only runs left held by another surface end here.
func (s *Service) endHeldChannelRuns(machine, session string) {
	for _, snap := range s.channelRuns("") {
		if snap.Held && snap.MachineID == machine && snap.SessionID == session {
			s.finishUnrelatedChannelRun(snap.ID)
		}
	}
}

// startChannelRun records a run and watches it. An earlier run of the same channel on the same conversation that has
// not answered yet is folded into this one: one answer covers both messages.
func (s *Service) startChannelRun(r *channel.Run) {
	s.startChannelRunForBinding(r, nil)
}

// startChannelRunForBinding records the run only if the binding that sent its message is still current.
// A nil binding is for callers outside the plugin binding lifecycle.
func (s *Service) startChannelRunForBinding(r *channel.Run, binding *threadBindingRef) {
	if r.MachineID == "" || r.SessionID == "" {
		s.logf("channels: %s: no conversation to follow", r.ID)
		return
	}
	c := &s.chans
	c.mu.Lock()
	s.loadChannelStateLocked(context.Background())
	if binding != nil && !c.bindingCurrent(*binding) {
		c.mu.Unlock()
		return
	}
	var folded []*channel.Run
	c.st.Runs, folded = c.foldChannelRun(r)
	gone := c.detachFoldedChannelRuns(folded)
	s.saveChannelStateLocked()
	c.mu.Unlock()
	s.followChannelRun(r, folded, gone)
}

// foldChannelRun stages a run without changing the live ones. Admission can
// commit this projection and its delivery receipt in one transaction.
func (c *channelsBook) foldChannelRun(r *channel.Run) ([]*channel.Run, []*channel.Run) {
	var folded []*channel.Run
	keep := make([]*channel.Run, 0, len(c.st.Runs)+1)
	for _, o := range c.st.Runs {
		// One answer covers both only when both go to the same place: a topic's reply never turns up in the private chat
		// (or another topic), nor the other way round.
		if o.Channel == r.Channel && o.MachineID == r.MachineID && o.SessionID == r.SessionID && !c.answering[o.ID] && !o.Recalled && !o.ReceiptPending &&
			r.SharesReplyDestination(o) && o.Ext["clarify"] == "" && r.Ext["clarify"] == "" &&
			o.Ext[assistantwire.FeishuReadChatKey] == "" && r.Ext[assistantwire.FeishuReadChatKey] == "" { // a /read is answered under its own message, alone
			folded = append(folded, o)
			r.Fold(o)
			continue
		}
		keep = append(keep, o)
	}
	return append(keep, r), folded
}

func (c *channelsBook) detachFoldedChannelRuns(folded []*channel.Run) map[string]*chanLive {
	gone := map[string]*chanLive{}
	for _, o := range folded {
		if p := c.live[o.ID]; p != nil {
			gone[o.ID] = p
			delete(c.live, o.ID)
		}
	}
	return gone
}

// stop ends a detached watcher. A finished run may already have put its answer in the progress message.
func (p *chanLive) stop() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return false
	}
	p.finished = true
	close(p.done)
	return true
}

func (s *Service) followChannelRun(r *channel.Run, folded []*channel.Run, gone map[string]*chanLive) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sink, _ := s.sinkFor(ctx, r.Channel)
	for _, o := range folded {
		ended := true
		if p := gone[o.ID]; p != nil {
			ended = p.stop()
		}
		if fs, ok := sink.(channelProgress); ok && ended {
			fs.folded(ctx, o, gone[o.ID])
		}
	}
	s.noteChannelConversation(r.Channel, r.MachineID, r.SessionID)
	s.channelsChanged()
	if ts, ok := sink.(channelTyping); ok {
		ts.typing(ctx, true)
	}
	go s.watchChannelRun(r)
}

func (s *Service) channelRunByID(id string) (*channel.Run, *chanLive) {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.st.Runs {
		if r.ID == id {
			return r, c.live[id]
		}
	}
	return nil, nil
}

// runExts are some of a run's channel values, read under the channels' lock.
func (s *Service) runExts(r *channel.Run, keys ...string) map[string]string {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = r.Ext[k]
	}
	return out
}

// setRunExt sets one of a run's channel values and keeps it.
func (s *Service) setRunExt(r *channel.Run, key, value string) {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Ext == nil {
		r.Ext = map[string]string{}
	}
	r.Ext[key] = value
	s.saveChannelStateLocked()
}

// sweepChannelRuns makes sure every run has its watcher (one lost to a restart).
func (s *Service) sweepChannelRuns() {
	c := &s.chans
	c.mu.Lock()
	s.loadChannelStateLocked(context.Background())
	var lost []*channel.Run
	for _, r := range c.st.Runs {
		if c.live[r.ID] == nil {
			lost = append(lost, r)
		}
	}
	c.mu.Unlock()
	if len(lost) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, r := range lost {
		if s.sinkReady(ctx, r.Channel) {
			go s.watchChannelRun(r)
		}
	}
}

// sinkReady: channel id can be answered now (the Feishu bot is connected and paired; a plugin's is there).
func (s *Service) sinkReady(ctx context.Context, id string) bool {
	if id == channel.Feishu {
		st, err := s.larkModule().StatusKept(ctx)
		return err == nil && st.Ready
	}
	_, ok := s.pluginChannel(ctx, id)
	return ok
}

// forgetChannelTurns drops what channel id waits on (unbound).
func (s *Service) forgetChannelTurns(id string) error {
	c := &s.chans
	c.mu.Lock()
	s.loadChannelStateLocked(context.Background())
	if !c.stLoaded {
		c.mu.Unlock()
		return errChannelsUnread
	}
	state := c.st
	state.Runs = slices.DeleteFunc(slices.Clone(state.Runs), func(r *channel.Run) bool { return r.Channel == id })
	state.Asks = slices.DeleteFunc(slices.Clone(state.Asks), func(a *channel.Ask) bool { return a.Channel == id })
	state.ChannelAnchor = state.ChannelAnchor.Without(id)
	if st := s.store(); st != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var err error
		if queue, ok := st.(channelAdmissionStore); ok && id != channel.Feishu {
			err = queue.CancelChannelAdmissions(ctx, id, map[string]any{channelsStateKey: state})
		} else {
			err = st.PutSetting(ctx, channelsStateKey, state)
		}
		if err != nil {
			c.mu.Unlock()
			return err
		}
	}
	removedConversation := len(state.ChannelAnchor) < len(c.st.ChannelAnchor)
	c.st = state
	c.bindings.invalidate(id)
	delete(c.lastEnded, id)
	c.list, c.listAt = nil, time.Now()
	c.mu.Unlock()
	if removedConversation {
		s.mcpChanges.Notify()
	}
	s.channelsChanged()
	return nil
}

// channelWaiting is how many answers and questions channel id waits on.
func (s *Service) channelWaiting(id string) channel.Waiting {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	s.loadChannelStateLocked(context.Background())
	w := channel.Waiting{Answers: channel.ActiveAnswers(c.st.Runs, id)}
	for _, a := range c.st.Asks {
		if a.Channel == id {
			w.Asks++
		}
	}
	return w
}

// errCannotSend: the channel has nowhere to send to yet (WeChat before the owner's first message); errNoChannel: the
// channel is gone (a plugin uninstalled).
var (
	errCannotSend = errors.New("cannot send yet")
	errNoChannel  = errors.New("no channel")
)

// chansNow is the channels' clock.
func (s *Service) chansNow() time.Time {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clock()
}

// unreachable: the call did not reach the hub, or did not come back (worth trying again).
func unreachable(err error) bool {
	return errors.Is(err, bus.ErrOffline) || errors.Is(err, rpc.ErrClosed) || errors.Is(err, context.DeadlineExceeded)
}

// cotItemsMost bounds what a run keeps of its turn's process.
const cotItemsMost = 2000

// runExt is one of a run's channel values, read under the channels' lock (a held run's next turn clears them).
func (s *Service) runExt(r *channel.Run, key string) string {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	return r.Ext[key]
}

// runItems is a copy of what the run saw of its turn's process.
func (s *Service) runItems(id string) (*chanLive, []proto.Item) {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.live[id]
	if p == nil {
		return nil, nil
	}
	return p, append([]proto.Item(nil), p.items...)
}

// runSteps is a copy of the tool-call lines the run saw.
func (s *Service) runSteps(id string) []string {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.live[id]; p != nil {
		return append([]string(nil), p.steps...)
	}
	return nil
}
