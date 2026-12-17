package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Hybrid listening (#33626, avatar_listen.go): the setting off opens nothing; the gates; what the listener's
// session.start says; the app's audio as it hears it (zeros while the model's speech plays); its calls never answered
// and its motions by priority; every fallback. No test here sleeps: the listener's timers run on fakeListenTimers, and
// a test waits only on what the call does.

// fakeListenTimers stands in for listenAfter: a test fires what is due itself.
type fakeListenTimers struct {
	mu     sync.Mutex
	timers []*fakeListenTimer
}

type fakeListenTimer struct {
	d       time.Duration
	f       func()
	stopped bool
}

// useFakeListenTimers puts fake timers in place of pl's listener's.
func useFakeListenTimers(pl *Plugin) *fakeListenTimers {
	ft := &fakeListenTimers{}
	pl.listenAfter = func(d time.Duration, f func()) func() bool {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		tm := &fakeListenTimer{d: d, f: f}
		ft.timers = append(ft.timers, tm)
		return func() bool {
			ft.mu.Lock()
			defer ft.mu.Unlock()
			was := !tm.stopped
			tm.stopped = true
			return was
		}
	}
	return ft
}

// armed are the timers not stopped or fired yet, by their delay.
func (ft *fakeListenTimers) armed() []time.Duration {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	var out []time.Duration
	for _, tm := range ft.timers {
		if !tm.stopped {
			out = append(out, tm.d)
		}
	}
	return out
}

// fire runs the armed timer of delay d (it must be there).
func (ft *fakeListenTimers) fire(t *testing.T, d time.Duration) {
	t.Helper()
	ft.mu.Lock()
	var tm *fakeListenTimer
	for _, x := range ft.timers {
		if !x.stopped && x.d == d {
			tm = x
			break
		}
	}
	if tm != nil {
		tm.stopped = true
	}
	ft.mu.Unlock()
	if tm == nil {
		t.Fatalf("no timer of %v armed (armed: %v)", d, ft.armed())
	}
	tm.f()
}

// listenCfg is a config with hybrid listening on for model m1.
func listenCfg() Config {
	return Config{AvatarListen: true, AvatarListenModels: []string{"m1"}}
}

// listenConv is a call that may have a listener (every gate open), built without its plugin's server: its listener's
// dials go to dial (nil: one that waits until it is cancelled).
func listenConv(t *testing.T, cfg Config, dial listenDialer) *conversation {
	t.Helper()
	if dial == nil {
		dial = func(ctx context.Context, _ *Provider, _ wire, _ string) (upLink, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pl := &Plugin{cfg: cfg, listenDial: dial}
	useFakeListenTimers(pl)
	return &conversation{pl: pl, ctx: ctx, cancel: cancel, out: make(chan outFrame, 64), version: 2, ready: true, up: newFakeLink(),
		p: &Provider{ID: "rt", Dialect: DialectLive, Tools: new(true)}, w: liveWire{}, model: "m1",
		av: &avatarStage{view: true, viewSaid: true, send: &avatarSender{},
			ctl: avatarControls{expressions: []string{"smile", "nod", "thinking", "tilt"}, extensions: []string{avatarListenExtension}}}}
}

// listening gives c a listener session that started (mu not held).
func listening(c *conversation) *listenSession {
	s := &listenSession{n: 1, ready: true, frames: make(chan []byte, 64), done: make(chan struct{}), cancel: func() {}, opened: time.Now()}
	c.mu.Lock()
	c.ls.n, c.ls.cur = 1, s
	c.mu.Unlock()
	return s
}

func TestListenSettingOffByDefaultAndModelAllowlist(t *testing.T) {
	var zero Config
	if zero.AvatarListen || zero.listensWith("rt", "m1") {
		t.Fatal("hybrid listening must be off by default")
	}
	on := Config{AvatarListen: true}
	if on.listensWith("rt", "m1") {
		t.Fatal("the switch alone opens nothing: no model is verified")
	}
	cfg := Config{AvatarListen: true, AvatarListenModels: listenModels([]string{" m1 ", "custom/m2", "m1", "has space", ""})}
	if !slices.Equal(cfg.AvatarListenModels, []string{"m1", "custom/m2"}) {
		t.Fatalf("cleaned allowlist: %q", cfg.AvatarListenModels)
	}
	for _, c := range []struct {
		provider, model string
		want            bool
	}{{"rt", "m1", true}, {"custom", "m2", true}, {"rt", "m2", false}, {"custom", "m3", false}, {"rt", "", false}} {
		if got := cfg.listensWith(c.provider, c.model); got != c.want {
			t.Errorf("%s/%s: %v", c.provider, c.model, got)
		}
	}
	off := cfg
	off.AvatarListen = false
	if off.listensWith("rt", "m1") {
		t.Fatal("off: no model listens")
	}
	merged, err := Merge(Sources{Form: json.RawMessage(`{"avatar_listen":true,"avatar_listen_models":["m1"," custom/m2 ","bad model"]}`)})
	if err != nil || !merged.AvatarListen || !slices.Equal(merged.AvatarListenModels, []string{"m1", "custom/m2"}) {
		t.Fatalf("form: %v %+v %q", err, merged.AvatarListen, merged.AvatarListenModels)
	}
	if merged, err = Merge(Sources{Form: json.RawMessage(`{"url":"wss://live.example.com/v1/live"}`), Key: "k"}); err != nil || merged.AvatarListen {
		t.Fatalf("a form without it: %v %v", err, merged.AvatarListen)
	}
}

func TestListenGates(t *testing.T) {
	now := time.Now()
	for _, g := range []struct {
		name string
		edit func(c *conversation)
		want string
	}{
		{"all open", func(*conversation) {}, ""},
		{"setting off", func(c *conversation) { c.pl.cfg.AvatarListen = false }, "off in the settings"},
		{"no plugin (a unit test's own call)", func(c *conversation) { c.pl = nil }, "off in the settings"},
		{"model not verified", func(c *conversation) { c.model = "m2" }, "the model is not verified to listen silently"},
		{"empty allowlist", func(c *conversation) { c.pl.cfg.AvatarListenModels = nil }, "the model is not verified to listen silently"},
		{"no avatar negotiated", func(c *conversation) { c.av = nil }, "the call has no avatar"},
		{"realtime dialect", func(c *conversation) { c.w = realtimeWire{} }, "the upstream is not the live dialect"},
		{"codex dialect", func(c *conversation) { c.w = codexWire{} }, "the upstream is not the live dialect"},
		{"avatar not shown", func(c *conversation) { c.av.view = false }, "the app does not show the avatar"},
		{"no avatar session", func(c *conversation) { c.av.send = nil }, "no avatar session"},
		{"no controls", func(c *conversation) { c.av.ctl = avatarControls{} }, "the avatar takes no expressions"},
		{"controls off", func(c *conversation) { c.av.ctlOff = true }, "the avatar takes no expressions"},
		{"v1 expressions only", func(c *conversation) { c.av.ctl.extensions = nil }, ""},
		{"listen.v1 only", func(c *conversation) { c.av.ctl.expressions = nil }, ""},
		{"no tools", func(c *conversation) { c.p.Tools = new(false) }, "the upstream takes no function tools"},
		{"tools refused", func(c *conversation) { c.toolless.Store(true) }, "the upstream takes no function tools"},
		{"paused", func(c *conversation) { c.sus.state = linkPaused }, "the call is paused"},
		{"on hold", func(c *conversation) { c.sus.onHold = true }, "the call is paused"},
		{"waking", func(c *conversation) { c.sus.state = linkWaking }, "the call is waking"},
		{"reconnecting", func(c *conversation) { c.ready, c.up = false, nil }, "the call's own session is not up"},
		{"before its first session", func(c *conversation) { c.ready = false }, "the call's own session is not up"},
		{"breaker", func(c *conversation) { c.ls.breakUntil = now.Add(time.Second) }, "the breaker is open"},
		{"off for the call", func(c *conversation) { c.ls.off = "it sent audio" }, "off for this call: it sent audio"},
		{"ended", func(c *conversation) { c.closed = true }, "the call ended"},
	} {
		c := listenConv(t, listenCfg(), nil)
		g.edit(c)
		if got := c.listenBlocked(now); got != g.want {
			t.Errorf("%s: blocked %q, want %q", g.name, got, g.want)
		}
	}
}

// With every gate open the call opens one listener, and only one; any gate closed opens none.
func TestListenOpensOnlyWhenAllowed(t *testing.T) {
	dials := make(chan string, 4)
	dial := func(ctx context.Context, p *Provider, w wire, model string) (upLink, error) {
		if _, ok := w.(liveWire); !ok {
			t.Errorf("the listener dials the live dialect, got %T", w)
		}
		dials <- p.ID + "/" + model
		<-ctx.Done()
		return nil, ctx.Err()
	}
	c := listenConv(t, Config{}, dial)
	c.mu.Lock()
	c.listenMaybeOpenLocked("test")
	n := c.ls.n
	c.mu.Unlock()
	if n != 0 || len(dials) != 0 {
		t.Fatal("the setting off opened a listener")
	}
	c = listenConv(t, listenCfg(), dial)
	c.mu.Lock()
	c.listenMaybeOpenLocked("test")
	c.listenMaybeOpenLocked("again")
	n = c.ls.n
	c.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d listeners opened", n)
	}
	if got := <-dials; got != "rt/m1" {
		t.Fatalf("dialed %s: the call's own provider and model", got)
	}
	c.mu.Lock()
	c.listenCloseLocked("test over")
	c.mu.Unlock()
}

// The listener's session.start, byte for byte (its instructions and its one tool are prompts: docs/assistant/prompts.md).
func TestGoldenListenStart(t *testing.T) {
	b, err := json.MarshalIndent(liveWire{}.start(listenStart(&Provider{ID: "rt", Dialect: DialectLive}, "m1")), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "listen.start", string(b)+"\n")
	for _, not := range []string{"tool_choice", "voice", "commentary"} {
		if strings.Contains(string(b), `"`+not+`"`) {
			t.Errorf("the listener's start has %s", not)
		}
	}
}

func TestParseListenMotion(t *testing.T) {
	for _, c := range []struct {
		args string
		ok   bool
		want listenMotion
	}{
		{`{"channel":"head","action":"nod","intensity":0.4,"duration_ms":800}`, true, listenMotion{"head", "nod", 0.4, 800}},
		{`{"channel":" Gaze ","action":"look_down","intensity":3,"duration_ms":9000}`, true, listenMotion{"gaze", "look_down", 1, 5000}},
		{`{"channel":"face","action":"smile","intensity":0.01,"duration_ms":10}`, true, listenMotion{"face", "smile", 0.1, 300}},
		{`{"channel":"face","action":"smile"}`, true, listenMotion{"face", "smile", 0.5, 1200}},
		{`{"channel":"voice","action":"nod"}`, false, listenMotion{}},
		{`{"channel":"head","action":"Nod!"}`, false, listenMotion{}},
		{`{"channel":"head"}`, false, listenMotion{}},
		{`not json`, false, listenMotion{}},
	} {
		got, ok := parseListenMotion(c.args)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: %+v %v, want %+v %v", c.args, got, ok, c.want, c.ok)
		}
	}
}

// A service that declared only controls version 1 gets the closest expression it declared, with the motion's strength
// and length; a motion with none there shows nothing.
func TestListenMotionAsVersionOne(t *testing.T) {
	full := []string{"smile", "surprised", "thinking", "blink", "nod", "tilt", "eyes_wide"}
	for _, c := range []struct {
		m        listenMotion
		declared []string
		want     map[string]any
	}{
		{listenMotion{"head", "nod", 0.4, 800}, full, map[string]any{"name": "nod", "intensity": 0.4, "duration_ms": 800}},
		{listenMotion{"face", "soft_smile", 0.6, 2000}, full, map[string]any{"name": "smile", "intensity": 0.33, "duration_ms": 2000}},
		{listenMotion{"gaze", "avert_down", 0.5, 1500}, full, map[string]any{"name": "thinking", "intensity": 0.2, "duration_ms": 1500}},
		{listenMotion{"head", "tilt_right", 0.5, 1500}, full, map[string]any{"name": "tilt", "intensity": 0.5, "duration_ms": 1500, "direction": "right"}},
		{listenMotion{"face", "surprised", 0.8, 1200}, []string{"eyes_wide"}, map[string]any{"name": "eyes_wide", "intensity": 0.72, "duration_ms": 1200}},
		{listenMotion{"face", "thinking", 0.6, 1200}, []string{"tilt"}, map[string]any{"name": "tilt", "intensity": 0.3, "duration_ms": 1200, "direction": "left"}},
		{listenMotion{"gaze", "center", 0.5, 1200}, full, nil},
		{listenMotion{"face", "neutral", 0.5, 1200}, full, nil},
		{listenMotion{"gesture", "wave_soft", 0.5, 1200}, []string{"nod"}, map[string]any{"name": "nod", "intensity": 0.25, "duration_ms": 1200}},
		{listenMotion{"head", "nod", 0.5, 1200}, []string{"smile"}, nil},
	} {
		name, body := c.m.v1(c.declared)
		if c.want == nil {
			if name != "" {
				t.Errorf("%s on %v: %s %v, want none", c.m.name(), c.declared, name, body)
			}
			continue
		}
		if name != c.want["name"] || fmt.Sprint(body) != fmt.Sprint(c.want) {
			t.Errorf("%s on %v: %s %v, want %v", c.m.name(), c.declared, name, body, c.want)
		}
	}
	for action := range listenV1 {
		found := false
		for _, actions := range listenChannels {
			found = found || slices.Contains(actions, action)
		}
		if !found {
			t.Errorf("listenV1 maps %q, which no channel has", action)
		}
	}
}

// The controls' declaration carries listen.v1 among its extensions; junk is left out, another version declares none.
func TestListenControlsExtension(t *testing.T) {
	k := parseAvatarControls(json.RawMessage(`{"version":1,"expressions":["nod"],"extensions":["listen.v1","Listen.v1","listen","x.v2","listen.v1"]}`))
	if !k.takes(avatarListenExtension) || !slices.Equal(k.extensions, []string{"listen.v1", "x.v2"}) {
		t.Fatalf("extensions %q", k.extensions)
	}
	if k := parseAvatarControls(json.RawMessage(`{"version":2,"extensions":["listen.v1"]}`)); k.takes(avatarListenExtension) {
		t.Fatal("another version declares nothing")
	}
	if k := parseAvatarControls(json.RawMessage(`{"version":1,"expressions":["nod"]}`)); k.takes(avatarListenExtension) || len(k.extensions) != 0 {
		t.Fatal("a version 1 service without extensions takes no motions")
	}
}

func TestListenBeats(t *testing.T) {
	t0 := time.Unix(1000, 0)
	var b listenBeats
	if over, _, _ := b.due(t0); over {
		t.Fatal("no utterance is open")
	}
	for i := range 40 { // 800 ms of voice
		b.voice(t0.Add(time.Duration(i)*20*time.Millisecond), 20*time.Millisecond)
	}
	end := t0.Add(780 * time.Millisecond)
	if over, _, wait := b.due(end.Add(time.Second)); over || wait != 500*time.Millisecond {
		t.Fatalf("1 s after the voice: not over yet, wait %v", wait)
	}
	if over, missed, _ := b.due(end.Add(listenBeatMost)); !over || !missed || b.misses != 1 {
		t.Fatalf("no call: missed (%v %v %d)", over, missed, b.misses)
	}
	// A call 0.8 s after the voice is a beat and starts the count over.
	b.voice(t0.Add(5*time.Second), 700*time.Millisecond)
	b.beat = t0.Add(5*time.Second + 800*time.Millisecond)
	if over, missed, _ := b.due(t0.Add(5*time.Second + listenBeatMost)); !over || missed || b.misses != 0 {
		t.Fatalf("a call: no miss (%v %v %d)", over, missed, b.misses)
	}
	// A short sound has no beat to miss.
	b.voice(t0.Add(10*time.Second), 300*time.Millisecond)
	if over, missed, _ := b.due(t0.Add(12 * time.Second)); !over || missed {
		t.Fatalf("a short sound: %v %v", over, missed)
	}
}

// The listener hears the app's audio as it comes, but zeros while the model's speech may still be in it (its play end
// and echoTail); its beats count the user's own voice only.
func TestListenHearsZerosWhileTheModelPlays(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	ft := useFakeListenTimers(c.pl)
	s := listening(c)
	pcm := tone(320, 3000)
	now := time.Now()
	c.mu.Lock()
	c.pace.playEnd = now.Add(time.Second)
	c.listenHeardLocked(now, pcm, true)
	c.listenHeardLocked(now.Add(time.Second+echoTail-time.Millisecond), pcm, true)
	echoVoice := c.ls.beats.voiced
	c.listenHeardLocked(now.Add(time.Second+echoTail), pcm, true)
	c.listenHeardLocked(now.Add(2*time.Second), make([]byte, len(pcm)), false)
	c.mu.Unlock()
	for i, want := range []string{"zeros", "zeros", "voice", "zeros"} {
		got := <-s.frames
		if len(got) != len(pcm) {
			t.Fatalf("frame %d: %d bytes, the app sent %d", i, len(got), len(pcm))
		}
		zeros := !slices.ContainsFunc(got, func(b byte) bool { return b != 0 })
		if (want == "zeros") != zeros {
			t.Fatalf("frame %d: zeros %v, want %s", i, zeros, want)
		}
	}
	if echoVoice != 0 || c.ls.beats.voiced != 20*time.Millisecond {
		t.Fatalf("beats counted %v during the echo window and %v after it", echoVoice, c.ls.beats.voiced)
	}
	if armed := ft.armed(); !slices.Equal(armed, []time.Duration{listenBeatMost}) {
		t.Fatalf("one beat timer armed, got %v", armed)
	}
	// A frame for a listener not started yet, or none, goes nowhere.
	c.mu.Lock()
	s.ready = false
	c.listenHeardLocked(now.Add(3*time.Second), pcm, true)
	c.mu.Unlock()
	if len(s.frames) != 0 {
		t.Fatal("a listener not started got audio")
	}
}

// Every fallback, as the listener's events come: its audio and text never reach the app, and the call goes on with the
// reply expressions alone.
func TestListenFallbacks(t *testing.T) {
	lostOnce := func(c *conversation) {
		s := c.ls.cur
		c.mu.Unlock()
		c.listenLost(s, fmt.Errorf("closed by the service"))
		c.mu.Lock()
	}
	for _, f := range []struct {
		name    string
		events  func(c *conversation, s *listenSession)
		off     string // "" still on
		cur     bool   // a listener is open (or opening) after
		reopens int    // listeners opened in all
	}{
		{"one audio delta", func(c *conversation, s *listenSession) {
			c.listenEventLocked(s, event{kind: evAudio, audio: make([]byte, 640)})
		}, "it sent audio (640 bytes, dropped)", false, 1},
		{"two pieces of text", func(c *conversation, s *listenSession) {
			c.listenEventLocked(s, event{kind: evAssistant, text: "嗯"})
			c.listenEventLocked(s, event{kind: evAssistant, text: "好"})
		}, "", true, 1},
		{"three pieces of text", func(c *conversation, s *listenSession) {
			for range 3 {
				c.listenEventLocked(s, event{kind: evAssistant, text: "嗯"})
			}
		}, "it wrote text 3 times", false, 1},
		{"a service error", func(c *conversation, s *listenSession) {
			c.listenEventLocked(s, event{kind: evError, code: "invalid_delegation"})
		}, "its service said error invalid_delegation", false, 1},
		{"one drop", func(c *conversation, s *listenSession) { lostOnce(c) }, "", true, 2},
		{"two drops", func(c *conversation, s *listenSession) {
			lostOnce(c)
			c.ls.cur.ready = true
			lostOnce(c)
		}, "lost 2 times", false, 2},
	} {
		c := listenConv(t, listenCfg(), nil)
		s := listening(c)
		c.mu.Lock()
		f.events(c, s)
		off, cur, n := c.ls.off, c.ls.cur != nil, c.ls.n
		leaked := c.ls.audioLeak
		c.listenCloseLocked("test over")
		c.mu.Unlock()
		if off != f.off || cur != f.cur || n != f.reopens {
			t.Errorf("%s: off %q open %v opened %d, want %q %v %d", f.name, off, cur, n, f.off, f.cur, f.reopens)
		}
		if f.name == "one audio delta" && leaked != 640 {
			t.Errorf("audio leak counted %d bytes", leaked)
		}
		if len(c.out) != 0 {
			t.Errorf("%s: %d frames went to the app", f.name, len(c.out))
		}
		select {
		case <-s.done:
		default:
			t.Errorf("%s: the session was not closed", f.name)
		}
		if f.off != "" && c.listenBlocked(time.Now()) != "off for this call: "+f.off {
			t.Errorf("%s: a later opening is not blocked: %q", f.name, c.listenBlocked(time.Now()))
		}
	}
}

// An avatar session that turns out to take no controls (RPC error 1400) closes the listener: nothing would show its
// motions. The call's end stops the breaker's timer and logs the call's listening.
func TestListenClosesWithoutControlsAndAtTheEnd(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	s := listening(c)
	c.avatarCtlAnswered(0, avatarCtlMotion, "head.nod", avatarCtlAnswer{err: avatarCtlUnsupported}, nil)
	c.mu.Lock()
	cur, why := c.ls.cur, c.listenBlocked(time.Now())
	c.mu.Unlock()
	if cur != nil || why != "the avatar takes no expressions" {
		t.Fatalf("after RPC error 1400: open %v, blocked %q", cur != nil, why)
	}
	select {
	case <-s.done:
	default:
		t.Fatal("not closed")
	}

	c = listenConv(t, listenCfg(), nil)
	ft := useFakeListenTimers(c.pl)
	listening(c)
	c.mu.Lock()
	c.listenBreakLocked(time.Now())
	line := c.listenEndLocked()
	c.mu.Unlock()
	if armed := ft.armed(); len(armed) != 0 {
		t.Fatalf("timers left armed at the end: %v", armed)
	}
	if !strings.HasPrefix(line, "listen: 1 sessions, ") || !strings.Contains(line, "audio leaked 0 bytes, text leaked 0 times") {
		t.Fatalf("the call's line: %q", line)
	}
}

// A start slower than listenStartMost leaves the reply expressions for now: the next opening tries again. A service
// that refuses the session ends it for the call.
func TestListenSlowOrRefusedStart(t *testing.T) {
	c := listenConv(t, listenCfg(), nil) // its dial waits until it is cancelled: never in time
	c.pl.listenStart = 30 * time.Millisecond
	c.mu.Lock()
	c.listenMaybeOpenLocked("test")
	c.mu.Unlock()
	waitFor(t, "the slow start given up", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.slow == 1 && c.ls.cur == nil
	})
	c.mu.Lock()
	off := c.ls.off
	c.listenMaybeOpenLocked("again")
	n := c.ls.n
	c.listenCloseLocked("test over")
	c.mu.Unlock()
	if off != "" || n != 2 {
		t.Fatalf("after a slow start: off %q, opened %d (want a new try)", off, n)
	}

	up := newFakeUpstream(t, func(u *fakeUpstream, conn *websocket.Conn, f map[string]any) {
		if f["type"] == "session.start" {
			u.send(conn, map[string]any{"type": "error", "error": map[string]any{"code": "unknown_parameter", "param": "session.tools"}})
		}
	})
	c = listenConv(t, listenCfg(), func(ctx context.Context, p *Provider, w wire, model string) (upLink, error) {
		return dialUpstream(ctx, &Provider{ID: "rt", URL: up.url(), Dialect: DialectLive, Key: "k"}, w, model)
	})
	c.mu.Lock()
	c.listenMaybeOpenLocked("test")
	c.mu.Unlock()
	waitFor(t, "the refused start ends it for the call", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.off != ""
	})
	if c.ls.off != "its service refused the session (unknown_parameter)" {
		t.Fatalf("off: %q", c.ls.off)
	}
}

// listenMissesMost utterances in a row without a motion trip the breaker: the listener closes for listenBreaker and
// opens again after it; a motion in time starts the count over.
func TestListenBreaker(t *testing.T) {
	c := listenConv(t, listenCfg(), nil)
	ft := useFakeListenTimers(c.pl)
	s := listening(c)
	t0 := time.Now()
	utter := func(at time.Time) {
		for i := range 40 {
			c.listenHeardLocked(at.Add(time.Duration(i)*20*time.Millisecond), tone(320, 3000), true)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range listenMissesMost - 1 {
		at := t0.Add(time.Duration(i) * 5 * time.Second)
		utter(at)
		c.listenBeatCheckLocked(at.Add(780*time.Millisecond + listenBeatMost))
	}
	if c.ls.beats.misses != listenMissesMost-1 || c.ls.cur != s {
		t.Fatalf("%d misses, open %v", c.ls.beats.misses, c.ls.cur == s)
	}
	// One in time: the count starts over.
	at := t0.Add(20 * time.Second)
	utter(at)
	c.listenMotionLocked(at.Add(780*time.Millisecond+800*time.Millisecond), `{"channel":"head","action":"nod","intensity":0.3,"duration_ms":800}`)
	c.listenBeatCheckLocked(at.Add(780*time.Millisecond + listenBeatMost))
	if c.ls.beats.misses != 0 {
		t.Fatalf("a motion in time left %d misses", c.ls.beats.misses)
	}
	for i := range listenMissesMost {
		at := t0.Add(30*time.Second + time.Duration(i)*5*time.Second)
		utter(at)
		c.listenBeatCheckLocked(at.Add(780*time.Millisecond + listenBeatMost))
	}
	if c.ls.cur != nil || c.ls.off != "" || !c.ls.breakUntil.After(t0) {
		t.Fatalf("after %d misses: open %v off %q breaker %v", listenMissesMost, c.ls.cur != nil, c.ls.off, c.ls.breakUntil)
	}
	if got := c.listenBlocked(c.ls.breakUntil.Add(-time.Millisecond)); got != "the breaker is open" {
		t.Fatalf("during the breaker: %q", got)
	}
	if !slices.Contains(ft.armed(), listenBreaker) {
		t.Fatalf("no timer for the breaker's end: %v", ft.armed())
	}
	c.ls.breakUntil = time.Time{} // its time is over
	c.mu.Unlock()
	ft.fire(t, listenBreaker)
	c.mu.Lock()
	if c.ls.cur == nil || c.ls.n != 2 {
		t.Fatalf("the breaker's end opened no listener (opened %d)", c.ls.n)
	}
	c.listenCloseLocked("test over")
}

// A motion goes to the avatar only in the listening window: not over an expression the user asked for, not once the
// reply has begun, not while the user still speaks.
func TestListenMotionPriority(t *testing.T) {
	nod := `{"channel":"head","action":"nod","intensity":0.3,"duration_ms":800}`
	now := time.Now()
	for _, p := range []struct {
		name string
		edit func(c *conversation)
		want string
	}{
		{"asked expression", func(c *conversation) { c.av.asked = now.Add(-time.Second) }, "an asked expression shows"},
		{"reply open", func(c *conversation) { c.replyOpen = true }, "the reply has begun"},
		{"avatar speaking", func(c *conversation) { c.av.cur = &avatarTurn{} }, "the reply has begun"},
		{"model's speech playing", func(c *conversation) { c.pace.playEnd = now.Add(-echoTail / 2) }, "the reply has begun"},
		{"after the reply's first audio", func(c *conversation) {
			c.ls.beats.last = now.Add(-time.Second)
			c.ls.asst = now.Add(-200 * time.Millisecond)
		}, "the reply has begun"},
		{"user still speaking", func(c *conversation) { c.pace.voice = now.Add(-50 * time.Millisecond) }, "the user is still speaking"},
		{"no avatar session", func(c *conversation) { c.av.send = nil }, "no avatar session"},
		{"not a motion", func(c *conversation) {}, "bad_args"},
	} {
		c := listenConv(t, listenCfg(), nil)
		listening(c)
		c.mu.Lock()
		p.edit(c)
		args := nod
		if p.want == "bad_args" {
			args = `{"channel":"voice"}`
		}
		c.listenMotionLocked(now, args)
		dropped, sent, beat := c.ls.dropped, c.ls.sent, c.ls.beats.beat
		c.listenCloseLocked("test over")
		c.mu.Unlock()
		if sent != 0 || dropped[p.want] != 1 {
			t.Errorf("%s: sent %d dropped %v, want dropped (%s)", p.name, sent, dropped, p.want)
		}
		if wantBeat := p.want != "bad_args"; beat.Equal(now) != wantBeat {
			t.Errorf("%s: a beat %v, want %v (a motion dropped is still a beat; a call that is no motion is none)", p.name, beat.Equal(now), wantBeat)
		}
	}
}

// listenUpstream is a service that tells the call's own session from its listener by its tools, answers both
// starts, and keeps what each connection got.
type listenUpstream struct {
	*fakeUpstream
	mu        sync.Mutex
	listeners []*websocket.Conn
	got       map[*websocket.Conn][]map[string]any
	mains     chan *websocket.Conn
	opened    chan *websocket.Conn
	answer    bool // answers the listener's start (else it never starts)
}

func newListenUpstream(t *testing.T) *listenUpstream {
	lu := &listenUpstream{got: map[*websocket.Conn][]map[string]any{}, mains: make(chan *websocket.Conn, 8),
		opened: make(chan *websocket.Conn, 8), answer: true}
	lu.fakeUpstream = newFakeUpstream(t, func(u *fakeUpstream, conn *websocket.Conn, f map[string]any) {
		lu.mu.Lock()
		lu.got[conn] = append(lu.got[conn], f)
		listener := slices.Contains(lu.listeners, conn)
		if f["type"] == "session.start" && isListenStart(f) {
			lu.listeners = append(lu.listeners, conn)
			listener = true
		}
		answer := lu.answer
		lu.mu.Unlock()
		if f["type"] != "session.start" {
			return
		}
		if !listener {
			u.send(conn, map[string]any{"type": "session.started", "session": map[string]any{"output_modalities": []string{"text"}}})
			lu.mains <- conn
			return
		}
		if answer {
			u.send(conn, map[string]any{"type": "session.started", "session": map[string]any{"output_modalities": []string{"text"}}})
		}
		lu.opened <- conn
	})
	return lu
}

func isListenStart(f map[string]any) bool {
	sess, _ := f["session"].(map[string]any)
	tools, _ := sess["tools"].([]any)
	if len(tools) != 1 {
		return false
	}
	tool, _ := tools[0].(map[string]any)
	return tool["name"] == listenTool
}

// frames is what conn got, of type typ ("" any).
func (lu *listenUpstream) frames(conn *websocket.Conn, typ string) []map[string]any {
	lu.mu.Lock()
	defer lu.mu.Unlock()
	var out []map[string]any
	for _, f := range lu.got[conn] {
		if typ == "" || f["type"] == typ {
			out = append(out, f)
		}
	}
	return out
}

func (lu *listenUpstream) listenerCount() int {
	lu.mu.Lock()
	defer lu.mu.Unlock()
	return len(lu.listeners)
}

// listenCall is a bound avatar call on a live-dialect upstream that takes function tools, whose avatar session
// declared ctl and is live, and whose app shows it (avatar_view on unless hidden).
type listenCall struct {
	t    *testing.T
	a    *app
	up   *listenUpstream
	main *websocket.Conn
	pl   *Plugin
	fake *fakeAvatar
	av   *ctlAvatarSession
	avs  chan *ctlAvatarSession
}

func newListenCall(t *testing.T, edit func(*Config), ctl avatarControls) *listenCall {
	t.Helper()
	ttsSrv := newMockTTSServer(t, `{"voices":["af_heart"]}`, func(w http.ResponseWriter, r *http.Request, req ttsSpeechRequest) {
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Audio-Sample-Rate", "24000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(taggedPCM(480, 4242))
	})
	up := newListenUpstream(t)
	hub := agentHub(t)
	pl := ttsPlugin(t, up.fakeUpstream, ttsSrv, hub.server(t), func(c *Config) {
		c.Providers[0].ID = "rt-listen"
		c.Providers[0].Tools = new(true)
		withAvatar(c)
		if edit != nil {
			edit(c)
		}
	})
	fake := newFakeAvatar()
	avs := make(chan *ctlAvatarSession, 4)
	fake.wrap = func(s *fakeAvatarSession) avatarLink {
		cs := &ctlAvatarSession{fakeAvatarSession: s, ctl: ctl}
		avs <- cs
		return cs
	}
	fake.attach(pl)
	useFakeListenTimers(pl)
	a := dialApp(t, pl, boundStart("a1", avatarStartMore))
	lc := &listenCall{t: t, a: a, up: up, main: recv(t, "the call's session", up.mains), pl: pl, fake: fake, avs: avs}
	a.until(ofType("ready"))
	lc.avatarUp()
	a.send(avatarView(true))
	return lc
}

// avatarUp waits for the call's next avatar session and has it go live.
func (lc *listenCall) avatarUp() {
	lc.t.Helper()
	lc.fake.session(lc.t)
	lc.av = recv(lc.t, "the avatar session", lc.avs)
	lc.av.ev.video(keyAU(), true, 0)
	lc.a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarLive })
}

// sync has the app's frames before it read (readApp takes them in order): a typed line reaches the call's own session.
func (lc *listenCall) sync(marker string) {
	lc.t.Helper()
	lc.a.send(map[string]any{"type": "text", "text": marker})
	lc.up.nextMatch("the typed "+marker, func(f map[string]any) bool {
		return f["type"] == "session.commentary.append" && strings.Contains(fmt.Sprint(f["content"]), marker)
	})
}

func (lc *listenCall) conv() *conversation {
	var c *conversation
	waitFor(lc.t, "the call", func() bool {
		lc.pl.open.Range(func(k, _ any) bool { c = k.(*conversation); return false })
		return c != nil
	})
	return c
}

// listener waits for the call's next listener to connect.
func (lc *listenCall) listener() *websocket.Conn {
	lc.t.Helper()
	return recv(lc.t, "a listener", lc.up.opened)
}

// recv waits for ch's next value (what is described in a failure).
func recv[T any](t *testing.T, what string, ch chan T) T {
	t.Helper()
	var v T
	waitFor(t, what, func() bool {
		select {
		case v = <-ch:
			return true
		default:
			return false
		}
	})
	return v
}

// motion has listener conn call avatar_motion with args on a client delegation of its own, as the service does.
func (lc *listenCall) motion(conn *websocket.Conn, id, args string) {
	lc.up.send(conn, map[string]any{"type": "session.delegation.created", "delegation": map[string]any{"id": id, "target": "client"}})
	lc.up.send(conn, map[string]any{"type": "response.event", "delegation_id": id, "event": map[string]any{
		"type": "function_call", "call_id": "inband_r_" + id, "name": listenTool, "arguments": args}})
}

// With the setting off (the default) an avatar call that has everything else opens no second session: the service
// sees the call's own, as on a build without hybrid listening.
func TestListenSettingOffOpensNoSecondSession(t *testing.T) {
	lc := newListenCall(t, nil, avatarControls{expressions: testControls.expressions, extensions: []string{avatarListenExtension}})
	lc.a.speak(400*time.Millisecond, true)
	lc.sync("one")
	c := lc.conv()
	c.mu.Lock()
	n, why := c.ls.n, c.listenBlocked(time.Now())
	c.mu.Unlock()
	if n != 0 || why != "off in the settings" || lc.up.connections() != 1 || lc.up.listenerCount() != 0 {
		t.Fatalf("setting off: %d listeners (%q), %d connections", n, why, lc.up.connections())
	}
	// A model not on the allowlist with the switch on: none either.
	lc = newListenCall(t, func(c *Config) { c.AvatarListen = true }, avatarControls{expressions: testControls.expressions, extensions: []string{avatarListenExtension}})
	lc.sync("two")
	c = lc.conv()
	c.mu.Lock()
	n, why = c.ls.n, c.listenBlocked(time.Now())
	c.mu.Unlock()
	if n != 0 || why != "the model is not verified to listen silently" || lc.up.connections() != 1 {
		t.Fatalf("no verified model: %d listeners (%q), %d connections", n, why, lc.up.connections())
	}
}

// With everything on, the listener starts text-only with its one tool and the strict instructions, no voice and no
// tool_choice; it hears the app's audio; its calls are never answered and nothing else is ever sent to it; its motion
// goes to the avatar as listen.v1's persona.avatar.motion; it is closed when the app stops showing the avatar, opened
// again when it shows it, and closed at hang-up.
func TestListenSessionEndToEnd(t *testing.T) {
	lc := newListenCall(t, func(c *Config) { c.AvatarListen, c.AvatarListenModels = true, []string{"m1"} },
		avatarControls{expressions: testControls.expressions, extensions: []string{avatarListenExtension}})
	conn := lc.listener()
	start := lc.up.frames(conn, "session.start")[0]
	sess := start["session"].(map[string]any)
	tools := sess["tools"].([]any)
	tool := tools[0].(map[string]any)
	audio := sess["audio"].(map[string]any)
	if fmt.Sprint(sess["output_modalities"]) != "[text]" || len(tools) != 1 || tool["name"] != listenTool || tool["type"] != "function" ||
		sess["model"] != "m1" || sess["instructions"] != prompts.RenderVoiceListen() || audio["output"] != nil ||
		fmt.Sprint(sess["delegation"]) != "map[type:client]" || fmt.Sprint(audio["format"]) != "map[rate:16000 type:audio/pcm]" {
		t.Fatalf("the listener's session.start: %v", start)
	}
	for _, k := range []string{"tool_choice", "voice", "extensions"} {
		if _, ok := sess[k]; ok {
			t.Fatalf("the listener's session.start has %s: %v", k, sess)
		}
	}
	if _, ok := start["tool_choice"]; ok {
		t.Fatal("tool_choice at the top")
	}
	c := lc.conv()
	waitFor(t, "the listener started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.cur != nil && c.ls.cur.ready
	})
	lc.a.sound(200*time.Millisecond, 0)
	waitFor(t, "the listener hears the app", func() bool { return len(lc.up.frames(conn, "session.input_audio.append")) >= 10 })

	// The model's speech plays: the listener hears zeros, the call's own session the app's audio.
	c.mu.Lock()
	c.pace.playEnd = time.Now().Add(time.Minute)
	c.mu.Unlock()
	before := len(lc.up.frames(conn, "session.input_audio.append"))
	lc.a.sound(200*time.Millisecond, 1234)
	waitFor(t, "the listener hears the frames", func() bool { return len(lc.up.frames(conn, "session.input_audio.append")) >= before+10 })
	waitFor(t, "the call's session hears them", func() bool { return framesOf(lc.up.fakeUpstream, 1234) >= 10 })
	for _, f := range lc.up.frames(conn, "session.input_audio.append")[before:] {
		b, _ := base64.StdEncoding.DecodeString(fmt.Sprint(f["audio"]))
		if len(b) != 640 || slices.ContainsFunc(b, func(x byte) bool { return x != 0 }) {
			t.Fatalf("the listener heard the app during the model's speech (%d bytes)", len(b))
		}
	}
	c.mu.Lock()
	c.pace.playEnd, c.pace.voice = time.Time{}, time.Time{} // played out long ago, and the user quiet since
	c.mu.Unlock()

	// Its calls: the motion goes to the avatar; nothing goes back to the listener, whatever it calls.
	lc.motion(conn, "d1", `{"channel":"head","action":"nod","intensity":0.35,"duration_ms":700}`)
	ops := lc.av.until(t, "ctl")
	var body map[string]any
	_ = json.Unmarshal(ops[len(ops)-1].pcm, &body)
	if body["_method"] != avatarCtlMotion || body["channel"] != "head" || body["action"] != "nod" || body["intensity"] != 0.35 ||
		body["duration_ms"] != float64(700) || body["source"] != "listener" {
		t.Fatalf("the avatar got %v", body)
	}
	lc.motion(conn, "d2", `{"channel":"face","action":"soft_smile","intensity":0.3,"duration_ms":1500}`)
	lc.av.until(t, "ctl")
	lc.sync("after the calls")
	for _, f := range lc.up.frames(conn, "") {
		switch f["type"] {
		case "session.start", "session.input_audio.append":
		default:
			t.Fatalf("the listener was sent %v", f["type"])
		}
	}

	// The app stops showing the avatar: the listener is closed at once; shown again (a new avatar session), a new one.
	lc.a.send(avatarView(false))
	waitFor(t, "the listener closed", func() bool { return len(lc.up.frames(conn, "session.close")) == 1 })
	lc.a.send(avatarView(true))
	lc.avatarUp()
	again := lc.listener()
	if again == conn || lc.up.listenerCount() != 2 {
		t.Fatalf("no new listener: %d", lc.up.listenerCount())
	}
	waitFor(t, "the new listener started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.cur != nil && c.ls.cur.ready
	})
	// The call pauses: closed; it wakes: a new one with the avatar's new session.
	c.mu.Lock()
	c.pause(time.Now())
	c.mu.Unlock()
	waitFor(t, "closed at the pause", func() bool { return len(lc.up.frames(again, "session.close")) == 1 })
	c.mu.Lock()
	why := c.listenBlocked(time.Now())
	c.mu.Unlock()
	if why != "no avatar session" && why != "the call is paused" {
		t.Fatalf("paused: %q", why)
	}
	c.rouse("test")
	lc.avatarUp()
	woken := lc.listener()
	waitFor(t, "the woken listener started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.cur != nil && c.ls.cur.ready
	})
	// Hang-up: closed.
	_ = lc.a.c.Close(websocket.StatusNormalClosure, "bye")
	waitFor(t, "closed at hang-up", func() bool { return len(lc.up.frames(woken, "session.close")) == 1 })
	if n := lc.up.listenerCount(); n != 3 {
		t.Fatalf("%d listeners", n)
	}
}

// A service that only declared controls version 1 gets the motion as the closest expression it declared.
func TestListenMotionToVersionOneService(t *testing.T) {
	lc := newListenCall(t, func(c *Config) { c.AvatarListen, c.AvatarListenModels = true, []string{"rt-listen/m1"} }, testControls)
	conn := lc.listener()
	c := lc.conv()
	waitFor(t, "the listener started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.cur != nil && c.ls.cur.ready
	})
	lc.motion(conn, "d1", `{"channel":"gaze","action":"look_down","intensity":0.5,"duration_ms":1200}`)
	ops := lc.av.until(t, "ctl")
	var body map[string]any
	_ = json.Unmarshal(ops[len(ops)-1].pcm, &body)
	if body["_method"] != avatarCtlExpression || body["name"] != "thinking" || body["intensity"] != 0.2 || body["duration_ms"] != float64(1200) {
		t.Fatalf("the avatar got %v", body)
	}
}

// The listener's audio and text never reach the app: an audio delta ends it for the call at once, and the call goes on.
func TestListenLeakNeverReachesTheApp(t *testing.T) {
	lc := newListenCall(t, func(c *Config) { c.AvatarListen, c.AvatarListenModels = true, []string{"m1"} },
		avatarControls{expressions: testControls.expressions, extensions: []string{avatarListenExtension}})
	conn := lc.listener()
	c := lc.conv()
	waitFor(t, "the listener started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.cur != nil && c.ls.cur.ready
	})
	lc.up.send(conn, map[string]any{"type": "session.output_transcript.delta", "delta": "LEAKED WORDS"})
	lc.up.send(conn, map[string]any{"type": "session.output_audio.delta", "delta": base64.StdEncoding.EncodeToString(tone(320, 999))})
	waitFor(t, "the listener closed", func() bool { return len(lc.up.frames(conn, "session.close")) == 1 })
	lc.sync("still here")
	c.mu.Lock()
	off, leaked, texts := c.ls.off, c.ls.audioLeak, c.ls.textLeaks
	c.mu.Unlock()
	if off != "it sent audio (640 bytes, dropped)" || leaked != 640 || texts != 1 {
		t.Fatalf("off %q, audio %d, text %d", off, leaked, texts)
	}
	if len(lc.a.audio) != 0 {
		t.Fatal("audio reached the app")
	}
	for {
		select {
		case f := <-lc.a.frames:
			if strings.Contains(fmt.Sprint(f), "LEAKED") {
				t.Fatalf("the listener's text reached the app: %v", f)
			}
			continue
		default:
		}
		break
	}
	lc.a.send(avatarView(false))
	lc.a.send(avatarView(true))
	lc.avatarUp()
	lc.sync("shown again")
	if n := lc.up.listenerCount(); n != 1 {
		t.Fatalf("a listener opened again after a leak: %d", n)
	}
}

// A listener the service drops is opened again once; a second drop ends it for the call.
func TestListenDropReconnectsOnce(t *testing.T) {
	lc := newListenCall(t, func(c *Config) { c.AvatarListen, c.AvatarListenModels = true, []string{"m1"} },
		avatarControls{expressions: testControls.expressions, extensions: []string{avatarListenExtension}})
	first := lc.listener()
	_ = first.Close(websocket.StatusGoingAway, "dropped")
	second := lc.listener()
	c := lc.conv()
	waitFor(t, "the second listener started", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.cur != nil && c.ls.cur.ready
	})
	_ = second.Close(websocket.StatusGoingAway, "dropped again")
	waitFor(t, "off for the call", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ls.off != ""
	})
	lc.sync("after")
	c.mu.Lock()
	off, n := c.ls.off, c.ls.n
	c.mu.Unlock()
	if off != "lost 2 times" || n != 2 || lc.up.listenerCount() != 2 {
		t.Fatalf("off %q after %d listeners (%d connected)", off, n, lc.up.listenerCount())
	}
}
