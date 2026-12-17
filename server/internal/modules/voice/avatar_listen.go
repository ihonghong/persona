package voice

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Hybrid listening (#33626, docs/assistant/voice.md 5.13 "Listening"). On an avatar call whose owner turned it on
// (Config.AvatarListen, off by default: it is billed by wall-clock time), a second session on the call's own upstream
// hears only the user and reacts once after each thing they say with one nonverbal motion of the avatar (a nod, a soft
// smile, a glance down), before the call's own session begins to answer: measured on a live-dialect service, its call
// comes 0.6–1.0 s after the user stops and ahead of the talking session's first audio. The call's own session, its
// replies' expressions (the model's tag, else the rule) and everything else are as they were; a call without the
// setting never opens one.
//
// What keeps it silent (measured: no audio and no text in 265 calls): output_modalities ["text"], one function tool
// (avatar_motion), the strict instructions (prompts voice/listen), no voice, no tool_choice (the service refuses the
// whole session.start with it), never a text frame of ours, and never an answer to its calls: an answered call makes it
// call again and again (55 calls in a minute, half of them with nobody speaking). Its delegations stay open.
//
// Who opens it (listenBlocked): the setting, an allowlisted model (Config.AvatarListenModels: verified silent), the live
// dialect, a call that negotiated the avatar while the app shows it (avatar_view on) and its session is up and takes
// controls. It uses the call's provider, credential and dialer (dialTLS: address by address, the first whose TLS
// completes). It hears the app's audio as the call's session does, frame for frame, but zeros while the model's speech
// may be in it (its play end plus echoTail), and is closed at the call's pause, when the app stops showing the avatar,
// when the avatar's session ends and at hang-up; it opens again, without anything to carry, when they come back.
//
// Nothing it says goes anywhere: its audio and text are counted, never sent to the app or the avatar. It falls back
// to the reply expressions alone: for the rest of the call on any audio, on listenTextLeaksMost pieces of text, on an
// error from the service, on a refused start and on a second drop (the first is reconnected once); for now on a start
// slower than listenStartMost (the next opening tries again); for listenBreaker after listenMissesMost utterances in a
// row it did not react to within listenBeatMost (nothing waits for it).
//
// Its motions (listenMotionLocked) go to the avatar only in the listening window: not within avatarAskedHold of an
// expression the user asked for, not once the model's reply has begun (its expression is the reply's own), and not
// while the user is still speaking. An avatar session that declared the listen.v1 controls extension gets them as
// persona.avatar.motion; one that only declared version 1 gets the closest expression it declared.

const (
	// avatarCtlMotion is listen.v1's control message: {"channel", "action", "intensity", "duration_ms", "source"}.
	avatarCtlMotion = "persona.avatar.motion"
	// avatarListenExtension is the controls extension a service declares to take avatarCtlMotion.
	avatarListenExtension = "listen.v1"
	// listenTool is the listen-only session's one function tool (mcp/voice/avatar_motion).
	listenTool = "avatar_motion"
	// listenTextLeaksMost pieces of text from the listener end it for the call (any audio does at once).
	listenTextLeaksMost = 3
	// listenMissesMost utterances in a row without a reaction trip the breaker.
	listenMissesMost = 3
	// listenQueueMost is how many frames of the app's audio wait for the listener's socket (one second of 20 ms
	// frames); more are dropped: the call's own session never waits for it.
	listenQueueMost = 50
	// listenModelsMost bounds the allowlist.
	listenModelsMost = 16
	// listenMotionsPerUtterance: the motions sent after one utterance at most (its prompt asks for 0 to 2).
	listenMotionsPerUtterance = 2
	// listenMotionsPerSecond: the listener's own control quota, apart from the replies' avatarCtlPerSecond.
	listenMotionsPerSecond = 3
)

// listenStartMost is the most the listener's connect and session.started take together (Plugin.listenStart in tests).
const listenStartMost = 3 * time.Second

// Hybrid listening's times (variables for tests).
var (
	// listenBeatMost is how long after the end of the user's voice the listener's call may come (measured at most
	// 1.0 s); past it the utterance's beat is missing.
	listenBeatMost = 1500 * time.Millisecond
	// listenBeatVoice is how much of the user's own voice makes an utterance whose beat counts (a short sound, which
	// the service may not take as a turn, does not).
	listenBeatVoice = 600 * time.Millisecond
	// listenBreaker is how long the listener stays closed once the breaker trips.
	listenBreaker = time.Minute
	// listenMidUtterance: a motion that comes this soon after the user's voice comes while they still speak.
	listenMidUtterance = 200 * time.Millisecond
)

// listenAfter runs f after d (time.AfterFunc, or the plugin's stand-in in tests) and returns what stops it.
func (c *conversation) listenAfter(d time.Duration, f func()) func() bool {
	if c.pl != nil && c.pl.listenAfter != nil {
		return c.pl.listenAfter(d, f)
	}
	return time.AfterFunc(d, f).Stop
}

// The channels of listen.v1 and their actions: the vocabulary of the avatar_motion tool and of persona.avatar.motion.
var listenChannels = map[string][]string{
	"face":    {"neutral", "soft_smile", "smile", "surprised", "eyes_wide", "thinking", "concerned", "shy"},
	"head":    {"nod", "double_nod", "shake_soft", "tilt_left", "tilt_right", "lean_in", "pull_back", "look_down"},
	"gaze":    {"center", "avert_up_right", "avert_up_left", "avert_down", "avert_side", "glance_away"},
	"blink":   {"blink", "slow_blink"},
	"gesture": {"hand_chin", "wave_soft", "hands_clasp", "shrug_soft"},
}

var listenAction = lazyre.New(`^[a-z][a-z_]{0,31}$`)

// listenModelPattern is an allowlist entry: "<model>" or "<provider>/<model>".
var listenModelPattern = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,159}$`)

// listenModels cleans the allowlist: entries trimmed, malformed and repeated ones dropped, at most listenModelsMost.
func listenModels(in []string) []string {
	var out []string
	for _, m := range in {
		m = strings.TrimSpace(m)
		if listenModelPattern.MatchString(m) && !slices.Contains(out, m) && len(out) < listenModelsMost {
			out = append(out, m)
		}
	}
	return out
}

// listensWith: hybrid listening is on and provider's model is one verified to stay silent as a listener.
func (cfg *Config) listensWith(provider, model string) bool {
	if !cfg.AvatarListen || model == "" {
		return false
	}
	return slices.Contains(cfg.AvatarListenModels, model) || slices.Contains(cfg.AvatarListenModels, provider+"/"+model)
}

// listenMotion is one avatar_motion call, checked: a channel of listen.v1, an action's name (the avatar service
// corrects one on the wrong channel), its intensity in 0.1–1 and its duration in 300–5000 ms.
type listenMotion struct {
	channel, action string
	intensity       float64
	durationMS      int
}

// parseListenMotion reads a call's arguments; false: not a motion.
func parseListenMotion(args string) (listenMotion, bool) {
	var in struct {
		Channel    string   `json:"channel"`
		Action     string   `json:"action"`
		Intensity  *float64 `json:"intensity"`
		DurationMS *float64 `json:"duration_ms"`
	}
	if json.Unmarshal([]byte(args), &in) != nil {
		return listenMotion{}, false
	}
	m := listenMotion{channel: strings.ToLower(strings.TrimSpace(in.Channel)), action: strings.ToLower(strings.TrimSpace(in.Action)),
		intensity: 0.5, durationMS: 1200}
	if _, ok := listenChannels[m.channel]; !ok || !listenAction.MatchString(m.action) {
		return listenMotion{}, false
	}
	if in.Intensity != nil && !math.IsNaN(*in.Intensity) {
		m.intensity = min(1, max(0.1, *in.Intensity))
	}
	if in.DurationMS != nil && !math.IsNaN(*in.DurationMS) {
		m.durationMS = int(min(5000, max(300, *in.DurationMS)))
	}
	m.intensity = math.Round(m.intensity*100) / 100
	return m, true
}

func (m listenMotion) name() string { return m.channel + "." + m.action }

// listenPick is a version 1 expression a motion shows on a service that does not take listen.v1: the expression, its
// intensity's share of the motion's, and a tilt's direction.
type listenPick struct {
	name      string
	scale     float64
	direction string
}

// listenV1 are, by action (each action is on one channel only), the version 1 expressions a motion may show, the
// first one the session declared winning. An action without any (neutral, center) shows nothing there.
var listenV1 = map[string][]listenPick{
	"soft_smile": {{"smile", 0.55, ""}}, "smile": {{"smile", 1, ""}},
	"surprised": {{"surprised", 1, ""}, {"eyes_wide", 0.9, ""}}, "eyes_wide": {{"eyes_wide", 1, ""}, {"surprised", 0.8, ""}},
	"thinking": {{"thinking", 1, ""}, {"tilt", 0.5, "left"}}, "concerned": {{"thinking", 0.5, ""}, {"tilt", 0.4, "left"}},
	"shy": {{"smile", 0.4, ""}, {"tilt", 0.4, "right"}},
	"nod": {{"nod", 1, ""}}, "double_nod": {{"nod", 1, ""}}, "shake_soft": {{"tilt", 0.45, "left"}},
	"tilt_left": {{"tilt", 1, "left"}}, "tilt_right": {{"tilt", 1, "right"}}, "lean_in": {{"nod", 0.45, ""}},
	"pull_back": {{"surprised", 0.45, ""}}, "look_down": {{"thinking", 0.4, ""}},
	"avert_up_right": {{"thinking", 0.6, ""}}, "avert_up_left": {{"thinking", 0.6, ""}}, "avert_down": {{"thinking", 0.4, ""}},
	"avert_side": {{"thinking", 0.5, ""}}, "glance_away": {{"thinking", 0.45, ""}},
	"blink": {{"blink", 1, ""}}, "slow_blink": {{"blink", 1, ""}},
	"hand_chin": {{"thinking", 0.75, ""}}, "wave_soft": {{"smile", 0.7, ""}, {"nod", 0.5, ""}},
	"hands_clasp": {{"nod", 0.4, ""}}, "shrug_soft": {{"tilt", 0.65, "right"}},
}

// v1 is the version 1 expression m shows among declared, with its payload ("" none).
func (m listenMotion) v1(declared []string) (string, map[string]any) {
	for _, p := range listenV1[m.action] {
		if !slices.Contains(declared, p.name) {
			continue
		}
		body := map[string]any{"name": p.name, "intensity": math.Round(m.intensity*p.scale*100) / 100, "duration_ms": m.durationMS}
		if p.direction != "" {
			body["direction"] = p.direction
		}
		return p.name, body
	}
	return "", nil
}

// listenBeats follows the user's utterances for the listener's beats (under conversation.mu): an utterance is the
// user's own voice (not the model's echo) with gaps shorter than listenBeatMost; once it is over, the listener should
// have called by listenBeatMost after its last voice.
type listenBeats struct {
	from, last time.Time     // the open utterance's first and last voiced frames (from zero: none open)
	voiced     time.Duration // its own voice so far, by the audio's length
	beat       time.Time     // the listener's last call
	misses     int           // counted utterances in a row it did not react to in time
}

// voice: a frame of the user's own voice, d long, came at now.
func (b *listenBeats) voice(now time.Time, d time.Duration) {
	if b.from.IsZero() {
		b.from, b.voiced = now, 0
	}
	b.last = now
	b.voiced += d
}

// due checks the open utterance at now: over, it is closed, and missed says it had listenBeatVoice of voice and no
// call since it began (misses counts it; a call it had starts the count over). Not over yet: wait is how long until
// it may be.
func (b *listenBeats) due(now time.Time) (over, missed bool, wait time.Duration) {
	if b.from.IsZero() {
		return false, false, 0
	}
	if left := b.last.Add(listenBeatMost).Sub(now); left > 0 {
		return false, false, left
	}
	from, voiced := b.from, b.voiced
	b.from, b.voiced = time.Time{}, 0
	if voiced < listenBeatVoice {
		return true, false, 0
	}
	if !b.beat.Before(from) {
		b.misses = 0
		return true, false, 0
	}
	b.misses++
	return true, true, 0
}

// avatarListen is a call's hybrid listening (conversation.ls, under conversation.mu).
type avatarListen struct {
	// off: the listener is off for the rest of the call, and why ("" not).
	off string
	// cur is the listener's session (nil: none); n numbers them.
	cur *listenSession
	n   int
	// drops: the sessions that went away by themselves (the first is reconnected once).
	drops int
	// breakUntil: the breaker keeps it closed until then; breakStop stops the timer that opens it again.
	breakUntil time.Time
	breakStop  func() bool
	beats      listenBeats
	beatStop   func() bool // the timer that checks the open utterance (nil: none armed)
	// beatGen and breakGen name the timer armed last of each: one that fired as another was armed (or as it was
	// stopped) finds another number, and leaves the newer one alone.
	beatGen, breakGen uint64
	// sinceVoice: the motions sent since the user's own voice last came, at most listenMotionsPerUtterance.
	sinceVoice int
	// asst is when the model's speech last went to the app (speakOut): a motion after it, the user quiet since, is
	// late: the reply has begun.
	asst time.Time
	// What the call's log line counts: audio and text that leaked, slow starts, the sessions' wall-clock time
	// (billed), motions sent, and motions dropped by why.
	audioLeak, textLeaks, slow int
	billed                     time.Duration
	sent                       int
	dropped                    map[string]int
}

// listenSession is one listen-only session.
type listenSession struct {
	n      int
	why    string             // why it was opened (the log's)
	cancel context.CancelFunc // ends its dial, writer and reader
	frames chan []byte        // the app's audio for it
	done   chan struct{}      // closed by stop: the writer says session.close and closes the socket
	opened time.Time          // its dial began
	ready  bool               // its session started: it takes audio
	closed bool
	calls  int
}

// listenDialer opens the listener's socket (dialUpstream; tests may put a stand-in on Plugin.listenDial).
type listenDialer func(ctx context.Context, p *Provider, w wire, model string) (upLink, error)

// listenBlocked says why the call opens no listener now ("" it may; mu held).
func (c *conversation) listenBlocked(now time.Time) string {
	a := c.av
	switch {
	case c.pl == nil || !c.pl.cfg.AvatarListen: // no plugin: a conversation a unit test builds by itself
		return "off in the settings"
	case c.closed:
		return "the call ended"
	case a == nil:
		return "the call has no avatar"
	case c.ls.off != "":
		return "off for this call: " + c.ls.off
	case c.p == nil || c.w == nil:
		return "no upstream yet"
	}
	if _, ok := c.w.(liveWire); !ok {
		return "the upstream is not the live dialect"
	}
	switch {
	case !c.pl.cfg.listensWith(c.p.ID, c.model):
		return "the model is not verified to listen silently"
	case !c.listenToolsOK():
		return "the upstream takes no function tools"
	case !a.view:
		return "the app does not show the avatar"
	case a.send == nil:
		return "no avatar session"
	case a.ctlOff || !a.ctl.takes(avatarListenExtension) && len(a.ctl.expressions) == 0:
		return "the avatar takes no expressions"
	case c.sus.state == linkPaused || c.sus.onHold:
		return "the call is paused"
	case c.sus.state != "":
		return "the call is waking" // it opens once the woken session is live (flushRing)
	case !c.ready || c.up == nil:
		return "the call's own session is not up" // it opens once it is (connect)
	case now.Before(c.ls.breakUntil):
		return "the breaker is open"
	}
	return ""
}

// listenToolsOK: the call's provider declares function tools (the listener's one output is a tool) and its service
// has not refused them (mu held).
func (c *conversation) listenToolsOK() bool {
	declare, _ := c.p.toolsMode()
	return declare && !c.toolless.Load() && !c.pl.refusesTools(c.p.ID)
}

// listenMaybeOpenLocked opens a listener when the call may have one and has none (mu held).
func (c *conversation) listenMaybeOpenLocked(why string) {
	if c.ls.cur != nil || c.listenBlocked(time.Now()) != "" {
		return
	}
	c.ls.n++
	ctx, cancel := context.WithCancel(c.ctx)
	s := &listenSession{n: c.ls.n, why: why, cancel: cancel, frames: make(chan []byte, listenQueueMost), done: make(chan struct{}),
		opened: time.Now()}
	c.ls.cur = s
	c.ls.beats = listenBeats{beat: c.ls.beats.beat}
	c.ls.sinceVoice = 0 // the last listener's motions are not this one's
	p, model := c.p, c.model
	dial, most := c.pl.listenDial, cmp.Or(c.pl.listenStart, listenStartMost)
	if dial == nil {
		dial = dialUpstream
	}
	go c.listenRun(ctx, s, dial, p, model, most)
}

// listenStart is what a listener of provider p's model starts with (liveWire.start): the call's input rate, text-only
// output (so no voice), the strict instructions and avatar_motion alone; never a tool_choice, which the measured
// service refuses with the whole frame.
func listenStart(p *Provider, model string) session {
	tool := prompts.Tool(listenTool)
	return session{Model: model, InputRate: p.inputRate(), TextOnly: true, Instructions: prompts.RenderVoiceListen(),
		Tools: []toolDecl{{Type: "function", Name: listenTool, Description: tool.Description, Parameters: tool.InputSchema}}}
}

// listenRun opens session s, starts it within most and reads it until it ends.
func (c *conversation) listenRun(ctx context.Context, s *listenSession, dial listenDialer, p *Provider, model string, most time.Duration) {
	w := liveWire{}
	sctx, cancel := context.WithTimeout(ctx, most)
	up, err := dial(sctx, p, w, model)
	var started event
	if err == nil {
		_, err = startUpstream(sctx, up, w, p, listenStart(p, model), func(e event) { started = e })
	}
	slow := errors.Is(sctx.Err(), context.DeadlineExceeded)
	cancel()
	c.mu.Lock()
	if c.ls.cur != s || s.closed {
		c.mu.Unlock()
		if up != nil {
			_ = up.CloseNow()
		}
		return
	}
	took := logDur(time.Since(s.opened))
	var refused *sessionRefused
	switch {
	case err == nil && nonTextModalities(started.modalities):
		_ = up.CloseNow()
		c.listenOffLocked("its service did not grant text-only output (" + listenSafeList(started.modalities) + ")")
		c.mu.Unlock()
		return
	case err == nil:
	case slow:
		c.ls.slow++
		c.listenCloseLocked(fmt.Sprintf("it did not start within %v: the reply expressions for now", logDur(most)))
		c.mu.Unlock()
		return
	case errors.As(err, &refused):
		c.listenOffLocked("its service refused the session (" + listenSafe(firstNonEmpty(refused.code, refused.param)) + ")")
		c.mu.Unlock()
		return
	default:
		c.mu.Unlock()
		c.listenLost(s, fmt.Errorf("start: %w", err))
		return
	}
	s.ready = true
	c.ls.beats = listenBeats{beat: c.ls.beats.beat} // an utterance it did not hear from its start is not its to answer
	c.logf("listen: session %d started in %v (%s)", s.n, took, s.why)
	c.mu.Unlock()
	go c.listenWrite(ctx, s, up)
	for {
		typ, b, err := up.Read(ctx)
		if err != nil {
			c.listenLost(s, err)
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		events := w.decode(b)
		c.mu.Lock()
		if c.ls.cur != s || s.closed {
			c.mu.Unlock()
			return
		}
		for _, e := range events {
			if c.listenEventLocked(s, e); c.ls.cur != s {
				break
			}
		}
		c.mu.Unlock()
	}
}

// listenWrite writes the app's audio to the listener until it is stopped, then closes it. Its stop (s.done) comes
// before any frame still queued, and cuts a write under way short, so a stalled socket never holds it; the session's
// context ends with the writer, however it ends.
func (c *conversation) listenWrite(ctx context.Context, s *listenSession, up upLink) {
	defer s.cancel()
	w := liveWire{}
	audio, stop := context.WithCancel(ctx) // the audio writes': ends at the stop
	defer stop()
	go func() {
		select {
		case <-s.done:
			stop()
		case <-audio.Done():
		}
	}()
	for {
		select { // a stop goes first, whatever is queued
		case <-s.done:
			listenSayClose(up)
			return
		case <-ctx.Done():
			_ = up.CloseNow()
			return
		default:
		}
		select {
		case pcm := <-s.frames:
			wctx, cancel := context.WithTimeout(audio, upWriteTimeout)
			err := writeJSON(wctx, up, w.audio(pcm))
			cancel()
			switch {
			case err == nil:
			case audio.Err() != nil: // stopped, or the call ended, under the write: its frame may be half sent
				_ = up.CloseNow()
				return
			default:
				c.listenLost(s, err)
				_ = up.CloseNow()
				return
			}
		case <-s.done:
			listenSayClose(up)
			return
		case <-ctx.Done():
			_ = up.CloseNow()
			return
		}
	}
}

// listenCloseMost is how long the listener's session.close may take to write; a socket that does not take it in time
// is dropped at once.
const listenCloseMost = time.Second

// listenSayClose ends a listener's socket: session.close, then the close handshake; dropped at once when the frame
// does not go.
func listenSayClose(up upLink) {
	ctx, cancel := context.WithTimeout(context.Background(), listenCloseMost)
	err := writeJSON(ctx, up, liveWire{}.close())
	cancel()
	if err != nil {
		_ = up.CloseNow()
		return
	}
	if up.Close(websocket.StatusNormalClosure, "listener closed") != nil {
		_ = up.CloseNow()
	}
}

// listenToken is what of a listener service's own words the log keeps (a tool's name, an error's code or field, an
// output modality): an identifier, else "-". Never the model's text, a name or a link.
var listenToken = lazyre.New(`^[a-z][a-z0-9_.]{0,47}$`)

func listenSafe(s string) string {
	if listenToken.MatchString(s) {
		return s
	}
	return "-"
}

// listenSafeListMost is how many items of a service's list the log keeps; the rest are counted.
const listenSafeListMost = 8

func listenSafeList(list []string) string {
	kept := list[:min(len(list), listenSafeListMost)]
	out := make([]string, 0, len(kept)+1)
	for _, s := range kept {
		out = append(out, listenSafe(s))
	}
	if more := len(list) - len(kept); more > 0 {
		out = append(out, fmt.Sprintf("+%d", more))
	}
	return strings.Join(out, " ")
}

// listenLossWhy is how a listener's loss is logged: by its kind, never the error's words (a close reason is the
// service's own text).
func listenLossWhy(err error) string {
	switch status := websocket.CloseStatus(err); {
	case status != -1:
		return fmt.Sprintf("closed by its service (%d)", status)
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return "connection failed"
}

// listenEventLocked takes one event of listener s (mu held). Nothing of it is ever sent to the app or the avatar but
// its motions, and nothing is ever sent back: not a commentary, not a tool's result.
func (c *conversation) listenEventLocked(s *listenSession, e event) {
	switch e.kind {
	case evAudio:
		c.ls.audioLeak += len(e.audio)
		c.listenOffLocked(fmt.Sprintf("it sent audio (%d bytes, dropped)", len(e.audio)))
	case evAssistant:
		if e.text == "" {
			return // an empty delta carries no words: nothing leaked
		}
		c.ls.textLeaks++
		c.logf("listen: session %d wrote text (%d runes, dropped): %d of %d", s.n, len([]rune(e.text)), c.ls.textLeaks, listenTextLeaksMost)
		if c.ls.textLeaks >= listenTextLeaksMost {
			c.listenOffLocked(fmt.Sprintf("it wrote text %d times", c.ls.textLeaks))
		}
	case evError:
		c.listenOffLocked("its service said error " + listenSafe(e.code))
	case evToolCall:
		s.calls++
		if e.name != listenTool {
			c.logf("listen: session %d called %s: ignored", s.n, listenSafe(e.name))
			return
		}
		c.listenMotionLocked(time.Now(), e.args)
	}
}

// listenMotionLocked takes the listener's avatar_motion call at now (mu held): a beat, and the motion it asks for when
// the listening window is open.
func (c *conversation) listenMotionLocked(now time.Time, args string) {
	ls := &c.ls
	after := ""
	if !ls.beats.last.IsZero() {
		after = fmt.Sprintf(" %v after the user's voice", logDur(now.Sub(ls.beats.last)))
	}
	m, ok := parseListenMotion(args)
	if ok {
		ls.beats.beat = now // a call that is not a motion is no beat: a listener that only sends those trips the breaker
	}
	why := ""
	a := c.av
	switch {
	case !ok:
		why = "bad_args"
	case a == nil || a.send == nil || a.ctlOff:
		why = "no avatar session"
	case !a.asked.IsZero() && now.Sub(a.asked) < avatarAskedHold:
		why = "an asked expression shows" // P0: the user's own request
	case c.replyOpen || c.avatarSpeaking() || now.Before(c.pace.playEnd.Add(echoTail)) ||
		!ls.beats.last.IsZero() && ls.asst.After(ls.beats.last):
		why = "the reply has begun" // P1: the reply's own expression; a late call is dropped
	case !c.pace.voice.IsZero() && now.Sub(c.pace.voice) < listenMidUtterance:
		why = "the user is still speaking" // the listener reacts after an utterance, never inside one
	case ls.sinceVoice >= listenMotionsPerUtterance:
		why = "enough for this utterance"
	}
	if why == "" {
		// Its own quota (listenMotionsPerSecond): a listener calling without end never takes the replies' controls.
		if a.ctl.takes(avatarListenExtension) {
			if !c.avatarControlIn(&a.listenSent, listenMotionsPerSecond, avatarCtlMotion, m.name(), map[string]any{
				"channel": m.channel, "action": m.action, "intensity": m.intensity, "duration_ms": m.durationMS, "source": "listener"}, nil) {
				why = "not sent"
			}
		} else if name, body := m.v1(a.ctl.expressions); name == "" {
			why = "no such expression"
		} else if !c.avatarControlIn(&a.listenSent, listenMotionsPerSecond, avatarCtlExpression, name, body, nil) {
			why = "not sent"
		}
	}
	if why == "" {
		ls.sinceVoice++
	}
	label := "-"
	if ok {
		label = fmt.Sprintf("%s %.2f %dms", m.name(), m.intensity, m.durationMS)
	}
	if why != "" {
		if ls.dropped == nil {
			ls.dropped = map[string]int{}
		}
		ls.dropped[why]++
		c.logf("listen: motion %s%s: dropped (%s)", label, after, why)
		return
	}
	ls.sent++
	c.logf("listen: motion %s%s: sent", label, after)
}

// listenHeardLocked takes a frame of the app's audio, voiced or not, at now (mu held): to the listener as it is, or as
// zeros while the model's speech may be in it; and the user's own voice for its beats.
func (c *conversation) listenHeardLocked(now time.Time, b []byte, voiced bool) {
	s := c.ls.cur
	if s == nil || !s.ready || s.closed || len(b) == 0 {
		return
	}
	echo := now.Before(c.pace.playEnd.Add(echoTail))
	pcm := b
	if echo {
		pcm = make([]byte, len(b))
	}
	select {
	case s.frames <- pcm:
	default: // its socket is behind: the call's own session never waits for it
	}
	if !voiced || echo {
		return
	}
	c.ls.beats.voice(now, c.frameLen(len(b)))
	c.ls.sinceVoice = 0
	if c.ls.beatStop == nil {
		c.listenBeatArmLocked(listenBeatMost)
	}
}

// listenBeatArmLocked arms the beats' timer for d (mu held), under a number of its own.
func (c *conversation) listenBeatArmLocked(d time.Duration) {
	c.ls.beatGen++
	gen := c.ls.beatGen
	c.ls.beatStop = c.listenAfter(d, func() { c.listenBeatDue(gen) })
}

// listenBeatStopLocked stops the beats' timer, if armed (mu held): one that fired meanwhile finds another number.
func (c *conversation) listenBeatStopLocked() {
	c.ls.beatGen++
	if c.ls.beatStop != nil {
		c.ls.beatStop()
		c.ls.beatStop = nil
	}
}

// listenBeatDue: the beats' timer gen fired. One stopped or replaced meanwhile does nothing.
func (c *conversation) listenBeatDue(gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.ls.beatGen {
		return
	}
	c.ls.beatStop = nil
	c.listenBeatCheckLocked(time.Now())
}

// listenBeatCheckLocked checks the open utterance at now (mu held): not over, the timer is armed again for when it may
// be; over without its beat, a miss, and listenMissesMost in a row trip the breaker.
func (c *conversation) listenBeatCheckLocked(now time.Time) {
	s := c.ls.cur
	if s == nil || !s.ready || s.closed {
		return
	}
	over, missed, wait := c.ls.beats.due(now)
	switch {
	case !over:
		if wait > 0 && c.ls.beatStop == nil {
			c.listenBeatArmLocked(wait)
		}
	case missed:
		c.logf("listen: no motion within %v of the user's voice: %d in a row", logDur(listenBeatMost), c.ls.beats.misses)
		if c.ls.beats.misses >= listenMissesMost {
			c.listenBreakLocked(now)
		}
	}
}

// listenBreakLocked trips the breaker at now (mu held): the listener is closed for listenBreaker, then opens again if
// the call still may have it.
func (c *conversation) listenBreakLocked(now time.Time) {
	c.ls.breakUntil = now.Add(listenBreaker)
	c.ls.beats.misses = 0
	c.listenCloseLocked(fmt.Sprintf("%d utterances in a row without a motion: the reply expressions for %v", listenMissesMost, logDur(listenBreaker)))
	c.listenBreakStopLocked()
	gen := c.ls.breakGen
	c.ls.breakStop = c.listenAfter(listenBreaker, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if gen != c.ls.breakGen {
			return // stopped or tripped again meanwhile
		}
		c.ls.breakStop, c.ls.breakUntil = nil, time.Time{}
		c.listenMaybeOpenLocked("the breaker closed again")
	})
}

// listenBreakStopLocked stops the breaker's timer, if armed (mu held): one that fired meanwhile finds another number.
func (c *conversation) listenBreakStopLocked() {
	c.ls.breakGen++
	if c.ls.breakStop != nil {
		c.ls.breakStop()
		c.ls.breakStop = nil
	}
}

// listenSpokeLocked: the model's speech went to the app at now (speakOut; mu held).
func (c *conversation) listenSpokeLocked(now time.Time) { c.ls.asst = now }

// listenCloseLocked closes the listener's session, if any, saying why (mu held).
func (c *conversation) listenCloseLocked(why string) {
	s := c.ls.cur
	if s == nil {
		return
	}
	c.ls.cur = nil
	s.closed = true
	c.listenBeatStopLocked()
	held := time.Since(s.opened)
	c.ls.billed += held
	if s.ready {
		close(s.done) // the writer says session.close and closes it
	} else {
		s.cancel() // its dial or start is under way
	}
	c.logf("listen: session %d closed after %v (%d calls): %s", s.n, logDur(held), s.calls, why)
}

// listenOffLocked closes the listener for the rest of the call (mu held).
func (c *conversation) listenOffLocked(why string) {
	if c.ls.off != "" {
		return
	}
	c.ls.off = why
	c.listenBreakStopLocked()
	if c.ls.cur != nil {
		c.listenCloseLocked("off for the rest of the call (" + why + "): the reply expressions only")
		return
	}
	c.logf("listen: off for the rest of the call (%s): the reply expressions only", why)
}

// listenLost: listener s went away by itself (its socket failed or its service closed it). The first such loss of the
// call opens it again at once; the next one ends it for the call.
func (c *conversation) listenLost(s *listenSession, why error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ls.cur != s || s.closed || c.closed {
		return
	}
	c.ls.drops++
	c.listenCloseLocked("lost (" + listenLossWhy(why) + ")")
	if c.ls.drops > 1 {
		c.listenOffLocked(fmt.Sprintf("lost %d times", c.ls.drops))
		return
	}
	c.listenMaybeOpenLocked("reconnect")
}

// listenEndLocked ends the call's listening (mu held): its session closed, the breaker's timer stopped; and returns its
// log line (listenSummaryLocked).
func (c *conversation) listenEndLocked() string {
	c.listenCloseLocked("the call ended")
	c.listenBeatStopLocked()
	c.listenBreakStopLocked()
	return c.listenSummaryLocked()
}

// listenSummaryLocked is the call's listening line at its end (mu held; "" when it never listened).
func (c *conversation) listenSummaryLocked() string {
	ls := &c.ls
	if ls.n == 0 && ls.off == "" {
		return ""
	}
	var dropped []string
	for _, why := range slices.Sorted(maps.Keys(ls.dropped)) {
		dropped = append(dropped, fmt.Sprintf("%s %d", why, ls.dropped[why]))
	}
	return fmt.Sprintf("listen: %d sessions, %v of listening (billed by wall-clock time), motions sent %d, dropped %d%s, "+
		"audio leaked %d bytes, text leaked %d times, slow starts %d, drops %d%s", ls.n, logDur(ls.billed), ls.sent,
		sum(ls.dropped), parenthesized(dropped), ls.audioLeak, ls.textLeaks, ls.slow, ls.drops, offNote(ls.off))
}

func offNote(off string) string {
	if off == "" {
		return ""
	}
	return ", off: " + off
}

func parenthesized(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

func sum(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}
