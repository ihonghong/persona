package meetingbot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// refusingExtension is a meeting_audio extension that behaves as the Feishu one does when the endpoint is refused: it
// asks for the endpoint again as soon as it is refused, until it gets a URL or a stop. With a URL it negotiates
// protocol 2 and sends one audio chunk; on stop it waits for the answer to an ask still open, then answers done.
type refusingExtension struct {
	srv *httptest.Server

	mu    sync.Mutex
	conns int
	asks  int
	stops int
	ends  []time.Time // when each connection's handler finished
}

func newRefusingExtension(t *testing.T) *refusingExtension {
	t.Helper()
	x := &refusingExtension{}
	x.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		defer func() {
			x.mu.Lock()
			x.ends = append(x.ends, time.Now())
			x.mu.Unlock()
		}()
		ctx := r.Context()
		if _, _, err := c.Read(ctx); err != nil { // start
			return
		}
		x.mu.Lock()
		x.conns++
		x.mu.Unlock()
		write := func(f extwire.MeetingAudioFrame) error {
			raw, _ := json.Marshal(f)
			return c.Write(ctx, websocket.MessageText, raw)
		}
		open, stopped := 0, false
		ask := func() error {
			x.mu.Lock()
			x.asks++
			n := x.asks
			x.mu.Unlock()
			open++
			return write(extwire.MeetingAudioFrame{Type: extwire.MAFGetEndpoint, RequestID: extwire.MeetingAudioRequestID("ep-" + strconv.Itoa(n))})
		}
		if ask() != nil {
			return
		}
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return
			}
			var msg extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			switch msg.Type {
			case extwire.MAFEndpoint:
				open--
				switch {
				case stopped:
					if open == 0 {
						_ = write(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
						return
					}
				case msg.URL == "":
					if ask() != nil {
						return
					}
				default:
					_ = write(extwire.MeetingAudioFrame{Type: extwire.MAFReady, Protocol: extwire.MeetingAudioProtocolV2, UplinkSampleRate: 24000, UplinkFrameMs: 20})
					_ = c.Write(ctx, websocket.MessageBinary, make([]byte, 3200))
				}
			case extwire.MAFStop:
				x.mu.Lock()
				x.stops++
				x.mu.Unlock()
				stopped = true
				if open == 0 {
					_ = write(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
					return
				}
			}
		}
	}))
	t.Cleanup(x.srv.Close)
	return x
}

func (x *refusingExtension) counts() (conns, asks, stops int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.conns, x.asks, x.stops
}

func (x *refusingExtension) endTimes() []time.Time {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.ends)
}

func (x *refusingExtension) dial(dctx context.Context, _ string) (meetingAudioConn, error) {
	c, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(x.srv.URL, "http"), nil)
	if err != nil {
		return nil, err
	}
	return &testWSMeetingAudioConn{conn: c}, nil
}

func (f *fakeCaptureFeed) speakReasons() []recordingwire.SpeakUnavailable {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.speakWhy)
}

// startRefusalMeeting starts a meeting whose realtime endpoint answers fn(call) ("" refuses it with Feishu's 121005).
func startRefusalMeeting(t *testing.T, ext *refusingExtension, fn func(call int) string, tune func(*Service)) (*Service, *fakeFeishuServer, *fakeHost, *fakeCaptureFeed, context.Context) {
	t.Helper()
	feishu := newFakeFeishuServer(t)
	feishu.realtimeEndpointFn = fn
	feishu.realtimeErrCode = feishuRealtimeNoPermission
	feishu.realtimeErrMsg = "no permission"
	capPort := newFakeCapturePort(true)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	host := &fakeHost{
		t: t, runCtx: ctx, client: feishu.client(), ownerOpenID: "ou_owner", botOpenID: "ou_bot_self",
		enabled: true, cap: capPort, dialAudio: ext.dial,
	}
	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	tune(svc)
	svc.Start(ctx)
	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID: "evt_refused", MeetingNo: "123123123", CallID: "call_refused", Topic: "Weekly Sync",
		InviterOpenID: "ou_owner", InviterName: "Alex",
	})
	return svc, feishu, host, <-capPort.lastFeedOpened, ctx
}

// Feishu refusing a meeting's live audio (#28501): past the join grace one refusal stops the extension, the reason
// reaches the capture feed, an ask the extension sends before it takes the stop is answered without asking Feishu,
// the next probe waits for the slower schedule, and the probe that is granted (the host changed) brings the audio and
// the voice uplink back and clears the reason.
func TestRealtimeRefusedStopsExtensionAndProbesAgain(t *testing.T) {
	ext := newRefusingExtension(t)
	var callMu sync.Mutex
	var calls []time.Time
	svc, feishu, host, feed, ctx := startRefusalMeeting(t, ext, func(call int) string {
		callMu.Lock()
		calls = append(calls, time.Now())
		callMu.Unlock()
		if call < 3 {
			return ""
		}
		return "wss://realtime.example.com/ws?ticket=granted"
	}, func(s *Service) { s.SetRealtimeRefusal(-1, 300*time.Millisecond, 600*time.Millisecond) })

	waitUntil(t, "the first refused attempt ends", func() bool { return len(ext.endTimes()) == 1 })
	if conns, asks, stops := ext.counts(); conns != 1 || asks != 2 || stops != 1 {
		t.Fatalf("first attempt: connections %d, asks %d, stops %d; want 1, 2, 1", conns, asks, stops)
	}
	if hits := feishu.endpointHits.Load(); hits != 1 {
		t.Fatalf("realtime endpoint calls in the refused attempt = %d, want 1 (the second ask answered locally)", hits)
	}
	if got := feed.speakReasons(); !slices.Equal(got, []recordingwire.SpeakUnavailable{recordingwire.SpeakRealtimeRefused}) {
		t.Fatalf("feed reasons after the refusal = %v", got)
	}
	if sess := svc.findSession(feishu.joinMeetingID, "123123123"); sess == nil || sess.speakUnavailable() != recordingwire.SpeakRealtimeRefused {
		t.Fatal("session lost the refusal reason")
	}

	waitUntil(t, "the granted probe brings audio and the uplink back", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return len(feed.audio) > 0 && feed.canSpeak
	})
	conns, _, stops := ext.counts()
	if hits := feishu.endpointHits.Load(); hits != 3 || conns != 3 || stops != 2 {
		t.Fatalf("endpoint calls %d, extension connections %d, stops %d; want 3, 3, 2 (one call per probe)", hits, conns, stops)
	}
	ends := ext.endTimes()
	callMu.Lock()
	gotCalls := slices.Clone(calls)
	callMu.Unlock()
	// Each probe waits its delay after the refused attempt ended (300 ms, then 600 ms; some slack for scheduling).
	if len(ends) < 2 || len(gotCalls) != 3 || gotCalls[1].Sub(ends[0]) < 250*time.Millisecond || gotCalls[2].Sub(ends[1]) < 500*time.Millisecond {
		t.Fatalf("probes came too soon: attempts ended %v, endpoint calls %v", ends, gotCalls)
	}
	if got := feed.speakReasons(); !slices.Equal(got, []recordingwire.SpeakUnavailable{recordingwire.SpeakRealtimeRefused, ""}) {
		t.Fatalf("feed reasons after the grant = %v", got)
	}

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}
	host.logMu.Lock()
	logs := strings.Join(host.logs, "\n")
	host.logMu.Unlock()
	if !strings.Contains(logs, "category=permission_denied code=121005") || strings.Contains(logs, "category=meeting_state code=121005") {
		t.Fatalf("121005 from the realtime endpoint is not logged as permission_denied:\n%s", logs)
	}
	if !strings.Contains(logs, "next probe in 300ms") || !strings.Contains(logs, "next probe in 600ms") {
		t.Fatalf("the slower probe schedule is not in the logs:\n%s", logs)
	}
	if strings.Contains(logs, "ticket=granted") {
		t.Fatalf("logs leaked the endpoint URL:\n%s", logs)
	}
}

// Within the join grace a 121005 is still taken for the join race: the extension is answered and asks again, and is
// neither stopped nor told the meeting is refused.
func TestRealtimeRefusalWithinJoinGraceKeepsAnswering(t *testing.T) {
	ext := newRefusingExtension(t)
	svc, feishu, _, feed, ctx := startRefusalMeeting(t, ext, func(int) string { return "" },
		func(s *Service) { s.SetRealtimeRefusal(time.Hour) })

	waitUntil(t, "several asks answered", func() bool { return feishu.endpointHits.Load() >= 4 })
	if conns, _, stops := ext.counts(); conns != 1 || stops != 0 {
		t.Fatalf("within the grace: extension connections %d, stops %d; want 1, 0", conns, stops)
	}
	if got := feed.speakReasons(); len(got) != 0 {
		t.Fatalf("within the grace the feed was told %v", got)
	}

	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}
}

// The probe schedule after refusals in a row: 1, 2, then every 5 minutes by default.
func TestRealtimeRefusedDelays(t *testing.T) {
	svc := NewService(nil)
	var got []time.Duration
	for n := range 5 {
		got = append(got, svc.realtimeRefusedDelay(n))
	}
	if want := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute}; !slices.Equal(got, want) {
		t.Fatalf("delays = %v, want %v", got, want)
	}
	if svc.realtimeJoinGrace() < 30*time.Second || svc.realtimeJoinGrace() > time.Minute {
		t.Fatalf("join grace = %s, want 30 to 60 s", svc.realtimeJoinGrace())
	}
}

// The live card carries why Persona can only listen while it records (#28501); being able to speak wins, and other
// states carry nothing.
func TestLiveCardDataCarriesListenOnlyReason(t *testing.T) {
	svc := NewService(&fakeHost{t: t, enabled: true})
	sess := newSession(svc, nil, nil, "123123123", "m_listen", "Weekly Sync")
	sess.setSpeakUnavailable(recordingwire.SpeakRealtimeRefused)

	data, _ := sess.buildLiveCardData(t.Context(), larkmeetingwire.MeetingCardRecording)
	if data.CanSpeak || data.SpeakUnavailable != recordingwire.SpeakRealtimeRefused {
		t.Fatalf("recording card data = can_speak %v, reason %q", data.CanSpeak, data.SpeakUnavailable)
	}
	if data, _ := sess.buildLiveCardData(t.Context(), larkmeetingwire.MeetingCardEnded); data.SpeakUnavailable != "" {
		t.Fatalf("ended card data still carries %q", data.SpeakUnavailable)
	}
	sess.setAudioUplink(newAudioUplink(nil, &sync.Mutex{}, nil, extwire.MeetingAudioFrame{Protocol: extwire.MeetingAudioProtocolV2}))
	if data, _ := sess.buildLiveCardData(t.Context(), larkmeetingwire.MeetingCardRecording); !data.CanSpeak || data.SpeakUnavailable != "" {
		t.Fatalf("card data once it can speak = can_speak %v, reason %q", data.CanSpeak, data.SpeakUnavailable)
	}
}
