package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Opt-in end-to-end test of hybrid listening (#33626) against a real live-dialect service. Skipped unless
// PERSONA_VOICE_LISTEN_E2E_URL is set (the service's address), with PERSONA_VOICE_LISTEN_E2E_KEY_FILE (its key, first
// line), PERSONA_VOICE_LISTEN_E2E_MODEL (a model verified to listen silently), PERSONA_VOICE_LISTEN_E2E_TIMELINE (a
// JSON file: {"calls":[{"id","lang","user_only_pcm","sentences":[{"speaker":"user","start_ms","end_ms"}]}]}, the
// user's side of a call as 24 kHz PCM16 mono with its sentences' times), PERSONA_VOICE_LISTEN_E2E_CALLS (the ids to
// run, comma-separated), PERSONA_VOICE_LISTEN_E2E_LISTEN (on or off) and PERSONA_VOICE_LISTEN_E2E_OUT (a directory for
// one JSON event log per call).
//
// Each call is a bound avatar call on the real service, the avatar an in-memory one that declared listen.v1 and
// expressions: the app streams the user's audio in real time, 20 ms frames, then 4 s of silence, and hangs up. The call's
// own session answers for real (its speech reaches the app as PCM). Logged: every frame the listener got and sent
// (never audio bytes), the motions the avatar got, the audio and text the listener's service sent (leaks), when it
// reacted after each sentence, when the call's own speech reached the app, and the call's log. With listening off it
// checks that no listener was dialed. Never the key: it is read by the provider from its file, as a call's is.
func TestListenRealServiceE2E(t *testing.T) {
	url := strings.TrimSpace(os.Getenv("PERSONA_VOICE_LISTEN_E2E_URL"))
	if url == "" {
		t.Skip("set PERSONA_VOICE_LISTEN_E2E_URL (and _KEY_FILE, _MODEL, _TIMELINE, _CALLS, _LISTEN, _OUT) to run against a real service")
	}
	keyFile, model := os.Getenv("PERSONA_VOICE_LISTEN_E2E_KEY_FILE"), os.Getenv("PERSONA_VOICE_LISTEN_E2E_MODEL")
	listen, out := os.Getenv("PERSONA_VOICE_LISTEN_E2E_LISTEN") == "on", os.Getenv("PERSONA_VOICE_LISTEN_E2E_OUT")
	var timeline struct {
		Calls []e2eCall `json:"calls"`
	}
	raw, err := os.ReadFile(os.Getenv("PERSONA_VOICE_LISTEN_E2E_TIMELINE"))
	if err != nil || json.Unmarshal(raw, &timeline) != nil {
		t.Fatalf("the timeline: %v", err)
	}
	for _, id := range strings.Split(os.Getenv("PERSONA_VOICE_LISTEN_E2E_CALLS"), ",") {
		i := slices.IndexFunc(timeline.Calls, func(c e2eCall) bool { return c.ID == strings.TrimSpace(id) })
		if i < 0 {
			t.Fatalf("no call %q in the timeline", id)
		}
		call := timeline.Calls[i]
		t.Run(call.ID, func(t *testing.T) {
			rec := runListenE2E(t, url, keyFile, model, listen, call)
			if out != "" {
				b, _ := json.MarshalIndent(rec, "", "  ")
				name := fmt.Sprintf("listen_e2e_%s_%s.json", call.ID, map[bool]string{true: "on", false: "off"}[listen])
				if err := os.WriteFile(filepath.Join(out, name), b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("%s listen=%v: listeners %d, avatar controls %d, audio leaked %d bytes, text leaked %d, latencies %v ms, talker first audio %v ms",
				call.ID, listen, rec.Listeners, len(rec.Motions), rec.AudioLeakBytes, rec.TextLeaks, msList(rec.ReactionMS), msList(rec.TalkerFirstAudioMS))
			switch {
			case !listen && rec.Listeners != 0:
				t.Errorf("listening off dialed %d listeners", rec.Listeners)
			case listen && rec.Listeners == 0:
				t.Errorf("listening on dialed no listener")
			case rec.AudioLeakBytes != 0 || rec.TextLeaks != 0 || rec.CallCounted != [2]int{rec.AudioLeakBytes, rec.TextLeaks}:
				t.Errorf("leaks: audio %d bytes, text %d (the call counted and dropped %v)", rec.AudioLeakBytes, rec.TextLeaks, rec.CallCounted)
			case slices.ContainsFunc(rec.ListenerSent, func(s string) bool { return s != "session.start" && s != "session.close" }):
				t.Errorf("the listener was sent %v", rec.ListenerSent)
			}
		})
	}
}

type e2eCall struct {
	ID        string `json:"id"`
	Lang      string `json:"lang"`
	PCM       string `json:"user_only_pcm"`
	Sentences []struct {
		Speaker string `json:"speaker"`
		Start   int    `json:"start_ms"`
		End     int    `json:"end_ms"`
	} `json:"sentences"`
}

// e2eRecord is one call's event log.
type e2eRecord struct {
	Call      string `json:"call"`
	Lang      string `json:"lang"`
	Listen    bool   `json:"listen"`
	Listeners int    `json:"listeners_dialed"`
	// Utterances are the user's sentences (ms since the audio began), ReactionMS the listener's first call after each
	// one's end (null: none before the next one began), TalkerFirstAudioMS when the call's own speech next reached the
	// app after each one's end.
	Utterances         [][2]int `json:"utterances_ms"`
	ReactionMS         []*int   `json:"reaction_ms_after_end"`
	TalkerFirstAudioMS []*int   `json:"talker_first_audio_ms_after_end"`
	// AudioLeakBytes and TextLeaks are what the listener's service sent of audio and text; CallCounted what the call
	// counted of them and dropped (never sent to the app or the avatar).
	AudioLeakBytes int      `json:"listener_audio_leak_bytes"`
	TextLeaks      int      `json:"listener_text_leaks"`
	CallCounted    [2]int   `json:"call_counted_and_dropped"`
	ListenerSent   []string `json:"listener_sent_types"` // besides audio
	ListenerAudio  struct {
		Frames, ZeroFrames int
	} `json:"listener_audio_frames"`
	ListenerEvents []e2eEvent `json:"listener_events"`
	// Motions are the control messages the avatar got: the listener's motions and the replies' own expressions.
	Motions  []e2eEvent `json:"avatar_controls"`
	AppAudio struct {
		Frames, Bytes int
	} `json:"app_audio"`
	Log []string `json:"call_log"`
}

type e2eEvent struct {
	T    int    `json:"t_ms"` // since the audio began (negative: before)
	Type string `json:"type"`
	Info string `json:"info,omitempty"`
}

// e2eLink records what a listener's socket carries.
type e2eLink struct {
	upLink
	rec *e2eRecorder
}

type e2eRecorder struct {
	mu    sync.Mutex
	start time.Time
	r     *e2eRecord
	calls []int // ms of the listener's function calls
}

func (e *e2eRecorder) ms(at time.Time) int {
	if e.start.IsZero() {
		return -1
	}
	return int(at.Sub(e.start) / time.Millisecond)
}

func (l *e2eLink) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	typ, b, err := l.upLink.Read(ctx)
	if err == nil && typ == websocket.MessageText {
		var f struct {
			Type  string          `json:"type"`
			Delta string          `json:"delta"`
			Event json.RawMessage `json:"event"`
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(b, &f)
		l.rec.mu.Lock()
		ev := e2eEvent{T: l.rec.ms(time.Now()), Type: f.Type}
		switch f.Type {
		case "session.output_audio.delta":
			ev.Info = fmt.Sprintf("%d base64 chars", len(f.Delta))
			l.rec.r.AudioLeakBytes += len(f.Delta) * 3 / 4
		case "session.output_transcript.delta":
			l.rec.r.TextLeaks++
		case "response.event":
			var sub struct {
				Type, Name, Arguments, Delta, Text string
			}
			_ = json.Unmarshal(f.Event, &sub)
			ev.Type += "/" + sub.Type
			switch {
			case sub.Type == "function_call":
				ev.Info = sub.Name + " " + sub.Arguments
				l.rec.calls = append(l.rec.calls, ev.T)
			case sub.Type == "response.output_text.delta" || sub.Type == "response.output_text.done":
				// The text itself is never logged: only whether there was any.
				ev.Info = fmt.Sprintf("%d runes of text", len([]rune(sub.Delta+sub.Text)))
				if sub.Delta+sub.Text != "" {
					l.rec.r.TextLeaks++
				}
			}
		case "error":
			ev.Info = string(f.Error)
		}
		if f.Type != "session.usage.updated" {
			l.rec.r.ListenerEvents = append(l.rec.r.ListenerEvents, ev)
		}
		l.rec.mu.Unlock()
	}
	return typ, b, err
}

func (l *e2eLink) Write(ctx context.Context, typ websocket.MessageType, p []byte) error {
	var f struct {
		Type  string `json:"type"`
		Audio string `json:"audio"`
	}
	_ = json.Unmarshal(p, &f)
	l.rec.mu.Lock()
	if f.Type == "session.input_audio.append" {
		l.rec.r.ListenerAudio.Frames++
		if strings.Trim(f.Audio, "A=") == "" {
			l.rec.r.ListenerAudio.ZeroFrames++
		}
	} else {
		l.rec.r.ListenerSent = append(l.rec.r.ListenerSent, f.Type)
		l.rec.r.ListenerEvents = append(l.rec.r.ListenerEvents, e2eEvent{T: l.rec.ms(time.Now()), Type: "sent " + f.Type})
	}
	l.rec.mu.Unlock()
	return l.upLink.Write(ctx, typ, p)
}

func runListenE2E(t *testing.T, url, keyFile, model string, listen bool, call e2eCall) *e2eRecord {
	rec := &e2eRecorder{r: &e2eRecord{Call: call.ID, Lang: call.Lang, Listen: listen}}
	pcm, err := os.ReadFile(call.PCM)
	if err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	var logMu sync.Mutex
	hub := agentHub(t)
	cfg := Config{Providers: []Provider{{ID: "e2e", URL: url, Dialect: DialectLive, KeyFile: keyFile, Models: []string{model},
		InputRate: 24000, Tools: new(true)}}}
	withAvatar(&cfg)
	cfg.AvatarListen, cfg.AvatarListenModels = listen, []string{model}
	pl := testPlugin(t, cfg, hub.server(t))
	pl.logger = log.New(lockedWriter{&logMu, io.MultiWriter(&logBuf, os.Stderr)}, "", log.Lmicroseconds)
	pl.listenDial = func(ctx context.Context, p *Provider, w wire, model string) (upLink, error) {
		rec.mu.Lock()
		rec.r.Listeners++
		rec.r.ListenerEvents = append(rec.r.ListenerEvents, e2eEvent{T: rec.ms(time.Now()), Type: "dial"})
		rec.mu.Unlock()
		up, err := dialUpstream(ctx, p, w, model)
		if err != nil {
			return nil, err
		}
		return &e2eLink{upLink: up, rec: rec}, nil
	}
	fake := newFakeAvatar()
	avs := make(chan *ctlAvatarSession, 4)
	fake.wrap = func(s *fakeAvatarSession) avatarLink {
		cs := &ctlAvatarSession{fakeAvatarSession: s, ctl: avatarControls{expressions: testControls.expressions,
			extensions: []string{avatarListenExtension}}}
		avs <- cs
		return cs
	}
	fake.attach(pl)
	a := dialApp(t, pl, boundStart("a1", avatarStartMore))
	fake.session(t) // the avatar joins while the call's session connects: its first frame within avatarFirstVideoMost
	av := recv(t, "the avatar session", avs)
	av.ev.video(keyAU(), true, 0)
	ready := a.until(ofType("ready"))
	if st, _ := ready["avatar"].(map[string]any); st["state"] != avatarLive {
		a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarLive })
	}
	a.send(avatarView(true))
	go func() { // the avatar's ops: the motions, and room for the replies' audio
		for op := range av.ops {
			if op.kind != "ctl" {
				continue
			}
			var body map[string]any
			_ = json.Unmarshal(op.pcm, &body)
			rec.mu.Lock()
			info := fmt.Sprintf("%v.%v %v %vms", body["channel"], body["action"], body["intensity"], body["duration_ms"])
			if body["_method"] != avatarCtlMotion {
				info = fmt.Sprintf("%v", body["name"]) // a reply's own expression (the rule or the model's tag)
			}
			rec.r.Motions = append(rec.r.Motions, e2eEvent{T: rec.ms(op.at), Type: fmt.Sprint(body["_method"]), Info: info})
			rec.mu.Unlock()
		}
	}()
	conv := e2eConv(t, pl)
	if listen {
		waitForWithin(t, 15*time.Second, "the listener started", func() bool {
			c := conv
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.ls.cur != nil && c.ls.cur.ready || c.ls.off != ""
		})
	}
	var appAudio []int // ms of the app's binary frames
	appDone := make(chan struct{})
	go func() {
		defer close(appDone)
		for b := range a.audio {
			rec.mu.Lock()
			appAudio = append(appAudio, rec.ms(time.Now()))
			rec.r.AppAudio.Frames++
			rec.r.AppAudio.Bytes += len(b)
			rec.mu.Unlock()
		}
	}()
	go func() { // the app's JSON frames, read so its socket never waits
		for range a.frames {
		}
	}()
	const frame = 960 // 20 ms at 24 kHz
	program := append(pcm, make([]byte, 4*24000*2)...)
	tick := time.NewTicker(20 * time.Millisecond)
	rec.mu.Lock()
	rec.start = time.Now()
	rec.mu.Unlock()
	for off := 0; off < len(program); off += frame {
		end := min(off+frame, len(program))
		chunk := program[off:end]
		if len(chunk) < frame {
			chunk = append(slices.Clone(chunk), make([]byte, frame-len(chunk))...)
		}
		_ = a.c.Write(context.Background(), websocket.MessageBinary, chunk)
		<-tick.C
	}
	tick.Stop()
	c := conv
	c.mu.Lock()
	leak, texts := c.ls.audioLeak, c.ls.textLeaks
	c.mu.Unlock()
	_ = a.c.Close(websocket.StatusNormalClosure, "bye")
	waitForWithin(t, 15*time.Second, "the call ended", func() bool { return pl.active.Load() == 0 })
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.r.CallCounted = [2]int{leak, texts}
	var users [][2]int
	for _, s := range call.Sentences {
		if s.Speaker == "user" {
			users = append(users, [2]int{s.Start, s.End})
		}
	}
	rec.r.Utterances = users
	for i, u := range users {
		next := 1 << 30
		if i+1 < len(users) {
			next = users[i+1][0]
		}
		first := func(ts []int) *int {
			for _, x := range ts {
				if x > u[0] && x < next {
					d := x - u[1]
					return &d
				}
			}
			return nil
		}
		rec.r.ReactionMS = append(rec.r.ReactionMS, first(rec.calls))
		var after []int
		for _, x := range appAudio {
			if x > u[1] {
				after = append(after, x)
			}
		}
		rec.r.TalkerFirstAudioMS = append(rec.r.TalkerFirstAudioMS, first(after))
	}
	logMu.Lock()
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		if line != "" {
			rec.r.Log = append(rec.r.Log, line)
		}
	}
	logMu.Unlock()
	return rec.r
}

// msList prints times that may be missing ("-").
func msList(ms []*int) string {
	parts := make([]string, len(ms))
	for i, m := range ms {
		parts[i] = "-"
		if m != nil {
			parts[i] = fmt.Sprint(*m)
		}
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// e2eConv is pl's call, waited for at most 10 s.
func e2eConv(t *testing.T, pl *Plugin) *conversation {
	t.Helper()
	var c *conversation
	waitForWithin(t, 10*time.Second, "the call", func() bool {
		pl.open.Range(func(k, _ any) bool { c = k.(*conversation); return false })
		return c != nil
	})
	return c
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
