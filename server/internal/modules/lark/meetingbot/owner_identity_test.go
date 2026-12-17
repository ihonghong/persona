package meetingbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/modules/lark/feishubot"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Secrets the tests hand out: none may reach a log line.
const (
	testUserToken  = "u-owner-secret-token"
	testUserURL    = "wss://realtime.example.com/ws?ticket=owner-secret-ticket"
	testOwnerLink  = "https://accounts.example.com/device?user_code=UC-SECRET"
	testTenantAuth = "Bearer tok" // the fake Feishu's tenant token
)

// identityFeishu is the fake Feishu with a realtime endpoint that answers the app's identity (the tenant token) and
// the owner's (a user token) apart; everything else is fakeFeishuServer's.
type identityFeishu struct {
	*fakeFeishuServer
	srv *httptest.Server

	mu sync.Mutex
	// asApp and asUser answer the endpoint per identity: a URL, or "" for Feishu's 121005 refusal.
	asApp  func(call int) string
	asUser func(call int, token string) string
	// gone is a user token Feishu refuses as a token, with goneCode (99991663 when 0).
	gone     string
	goneCode int

	appCalls, userCalls atomic.Int32
}

func newIdentityFeishu(t *testing.T) *identityFeishu {
	t.Helper()
	f := &identityFeishu{fakeFeishuServer: newFakeFeishuServer(t)}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open-apis/vc/v1/realtime/endpoint" {
			f.handle(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		f.mu.Lock()
		asApp, asUser, gone, goneCode := f.asApp, f.asUser, f.gone, f.goneCode
		f.mu.Unlock()
		if gone != "" && auth == "Bearer "+gone {
			f.userCalls.Add(1)
			if goneCode == 0 {
				goneCode = 99991663
			}
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": goneCode, "msg": "invalid access token"})
			return
		}
		url := ""
		if auth == testTenantAuth {
			if n := int(f.appCalls.Add(1)); asApp != nil {
				url = asApp(n)
			}
		} else if n := int(f.userCalls.Add(1)); asUser != nil {
			url = asUser(n, strings.TrimPrefix(auth, "Bearer "))
		}
		if url == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": feishuRealtimeNoPermission, "msg": "no permission"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"websocket_url": url}})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *identityFeishu) client() *feishubot.Client {
	return feishubot.New("cli_test", "secret", f.srv.URL)
}

// ownerCards are the authorization cards the owner was sent.
func (f *identityFeishu) ownerCards() []sentCardCall {
	f.fakeFeishuServer.mu.Lock()
	defer f.fakeFeishuServer.mu.Unlock()
	var out []sentCardCall
	for _, c := range f.sentCards {
		if strings.Contains(c.Content, i18n.T(i18n.En, "botcard-meeting.owner_grant_title")) {
			out = append(out, c)
		}
	}
	return out
}

// textsTo are the plain text messages sent to openID.
func (f *identityFeishu) textsTo(openID string) []string {
	f.fakeFeishuServer.mu.Lock()
	defer f.fakeFeishuServer.mu.Unlock()
	var out []string
	for _, c := range f.sentCards {
		if c.MsgType == "text" && c.ReceiveID == openID {
			var body struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal([]byte(c.Content), &body)
			out = append(out, body.Text)
		}
	}
	return out
}

// ownerHost is the fake extension manager with the owner's grant (larksync's, in production): a token when the owner
// granted one, a refresh of a refused one, and the one-tap authorization.
// fakeGrant is the owner's grant as larksync keeps it, shared by the hosts of a hub before and after a restart: a token
// when the owner authorized, a refresh of a refused one, and the one-tap authorization with the meetings waiting for
// it (each for as long as its context lives).
type fakeGrant struct {
	mu        sync.Mutex
	token     string // "" when the owner has not authorized
	refreshed string // what a refresh of a refused token gives ("" when the refresh is refused)
	askErr    error  // the device flow not offered
	block     bool   // an ask waits for its meeting to end (a slow DeviceBegin)
	asks      int
	askedAt   time.Time
	awaits    int
	pending   bool
	waiting   []grantWaiter
	askCtxs   []context.Context
	// othersAsked counts the asks for an owner who is not the one paired now with joining on (none is given)
	othersAsked int
}

type grantWaiter struct {
	ctx  context.Context
	done func()
}

// ownerHost is the fake extension manager with the owner's grant.
type ownerHost struct {
	*fakeHost
	g *fakeGrant
}

// pairedFor reports whether owner is the owner paired now with joining meetings on, as the extension manager gives
// the owner's grant only then (larkMeetingHost.grants); a call for anyone else is counted.
func (h *ownerHost) pairedFor(owner string) bool {
	_, paired, _, _, ok := h.BotClient()
	if ok && owner != "" && owner == paired && h.MeetingsEnabled() && !h.IsMember() {
		return true
	}
	h.g.mu.Lock()
	h.g.othersAsked++
	h.g.mu.Unlock()
	return false
}

func (h *ownerHost) OwnerMeetingToken(_ context.Context, owner, refused string) (string, bool, error) {
	if !h.pairedFor(owner) {
		return "", false, nil
	}
	h.g.mu.Lock()
	defer h.g.mu.Unlock()
	if refused != "" && refused == h.g.token {
		h.g.token = h.g.refreshed
	}
	return h.g.token, h.g.token != "", nil
}

func (h *ownerHost) AskOwnerMeetingGrant(ctx context.Context, owner string, done func()) (string, error) {
	if !h.pairedFor(owner) {
		return "", errors.New("the owner's authorization is not available on this server")
	}
	h.g.mu.Lock()
	h.g.asks++
	h.g.askedAt = time.Now()
	h.g.askCtxs = append(h.g.askCtxs, ctx)
	err, block := h.g.askErr, h.g.block
	if err == nil {
		h.g.pending = true
		h.g.waiting = append(h.g.waiting, grantWaiter{ctx, done})
	}
	h.g.mu.Unlock()
	if block {
		<-ctx.Done()
	}
	if err != nil {
		return "", err
	}
	return testOwnerLink, nil
}

func (h *ownerHost) AwaitOwnerMeetingGrant(ctx context.Context, owner string, done func()) bool {
	if !h.pairedFor(owner) {
		return false
	}
	h.g.mu.Lock()
	defer h.g.mu.Unlock()
	h.g.awaits++
	if !h.g.pending {
		return false
	}
	h.g.waiting = append(h.g.waiting, grantWaiter{ctx, done})
	return true
}

// tap is the owner confirming the authorization page: the grant is in and the meetings still waiting are told.
func (h *ownerHost) tap(token string) {
	h.g.mu.Lock()
	h.g.token, h.g.pending = token, false
	waiting := h.g.waiting
	h.g.waiting = nil
	h.g.mu.Unlock()
	for _, w := range waiting {
		if w.ctx.Err() == nil {
			go w.done()
		}
	}
}

func (h *ownerHost) asked() int {
	h.g.mu.Lock()
	defer h.g.mu.Unlock()
	return h.g.asks
}

func (h *ownerHost) awaited() int {
	h.g.mu.Lock()
	defer h.g.mu.Unlock()
	return h.g.awaits
}

func (h *ownerHost) allLogs() string {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	return strings.Join(h.logs, "\n")
}

// startOwnerMeeting starts a meeting on feishu whose meeting_audio extension is ext, with the owner's grant host.
func startOwnerMeeting(t *testing.T, feishu *identityFeishu, ext *refusingExtension, capPort recordingwire.Capture, opened chan *fakeCaptureFeed, token string, tune func(*Service)) (*Service, *ownerHost, *fakeCaptureFeed, context.Context) {
	t.Helper()
	return startOwnerMeetingWith(t, feishu, ext, capPort, opened, &fakeGrant{token: token}, tune)
}

func startOwnerMeetingWith(t *testing.T, feishu *identityFeishu, ext *refusingExtension, capPort recordingwire.Capture, opened chan *fakeCaptureFeed, g *fakeGrant, tune func(*Service)) (*Service, *ownerHost, *fakeCaptureFeed, context.Context) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	host := &ownerHost{fakeHost: &fakeHost{
		t: t, runCtx: ctx, client: feishu.client(), ownerOpenID: "ou_owner", botOpenID: "ou_bot_self",
		enabled: true, cap: capPort, dialAudio: ext.dial, prefAtt: recordingwire.AttendanceParticipant,
	}, g: g}
	svc := NewService(host)
	svc.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
	svc.SetAudioRetryDelay(20 * time.Millisecond)
	tune(svc)
	svc.Start(ctx)
	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID: "evt_owner", MeetingNo: "123123123", CallID: "call_owner", Topic: "Weekly Sync",
		InviterOpenID: "ou_owner", InviterName: "Alex",
	})
	return svc, host, <-opened, ctx
}

func endOwnerMeeting(t *testing.T, svc *Service, feishu *identityFeishu, ctx context.Context) {
	t.Helper()
	svc.OnEnded(ctx, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("svc.Wait: %v", err)
	}
}

// noSecretsLogged fails when a log line holds the owner's token, an endpoint URL or the authorization link.
func noSecretsLogged(t *testing.T, logs string) {
	t.Helper()
	for _, secret := range []string{testUserToken, "refreshed-secret", "ticket=", "wss://", testOwnerLink, "UC-SECRET"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("logs leaked %q:\n%s", secret, logs)
		}
	}
}

// Rule 1: the app is refused (121005) and the owner's token holds: the endpoint is asked as the owner at once, the
// audio comes, nothing is sent to the owner and Persona is never marked listen-only. The log says which identity
// was refused and which got it, never the token or the URL.
func TestRealtimeRefusedAppUsesOwnerTokenSilently(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	var tokens []string
	feishu.asUser = func(_ int, token string) string {
		feishu.mu.Lock()
		tokens = append(tokens, token)
		feishu.mu.Unlock()
		return testUserURL
	}
	ext := newRefusingExtension(t)
	capPort := newFakeCapturePort(true)
	svc, host, feed, ctx := startOwnerMeeting(t, feishu, ext, capPort, capPort.lastFeedOpened, testUserToken,
		func(s *Service) { s.SetRealtimeRefusal(-1, time.Hour) })

	waitUntil(t, "audio as the owner", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return len(feed.audio) > 0 && feed.canSpeak
	})
	feishu.mu.Lock()
	gotTokens := slices.Clone(tokens)
	feishu.mu.Unlock()
	if !slices.Equal(gotTokens, []string{testUserToken}) {
		t.Fatalf("user tokens sent = %v, want the owner's once", gotTokens)
	}
	if got := feed.speakReasons(); len(got) != 0 {
		t.Fatalf("the feed was told %v; the owner's identity got the audio", got)
	}
	if cards, asks := feishu.ownerCards(), host.asked(); len(cards) != 0 || asks != 0 {
		t.Fatalf("owner cards %d, authorization asks %d; want none for a valid token", len(cards), asks)
	}
	endOwnerMeeting(t, svc, feishu, ctx)
	logs := host.allLogs()
	if !strings.Contains(logs, "identity=app category=permission_denied code=121005") ||
		!strings.Contains(logs, "realtime endpoint granted meeting_id="+feishu.joinMeetingID) || !strings.Contains(logs, "identity=user") {
		t.Fatalf("logs do not say the app was refused and the owner's identity got it:\n%s", logs)
	}
	noSecretsLogged(t, logs)
}

// A token Feishu refuses as a token (the app token's codes a user token gets too, and the user token's own invalid
// 99991668 and expired 99991677) is refreshed silently and tried once more; a refresh that is refused asks the owner
// at once, in the same ask, not at the next probe an hour away.
func TestRealtimeOwnerTokenRefusedIsRefreshed(t *testing.T) {
	for _, code := range []int{99991663, codeUserTokenInvalid, codeUserTokenExpired} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			feishu := newIdentityFeishu(t)
			feishu.asApp = func(int) string { return "" }
			feishu.gone, feishu.goneCode = testUserToken, code
			feishu.asUser = func(_ int, token string) string { return testUserURL }
			ext := newRefusingExtension(t)
			capPort := newFakeCapturePort(true)
			svc, host, feed, ctx := startOwnerMeetingWith(t, feishu, ext, capPort, capPort.lastFeedOpened,
				&fakeGrant{token: testUserToken, refreshed: "refreshed-secret"},
				func(s *Service) { s.SetRealtimeRefusal(-1, time.Hour) })
			waitUntil(t, "audio with the refreshed token", func() bool {
				feed.mu.Lock()
				defer feed.mu.Unlock()
				return len(feed.audio) > 0
			})
			if cards := feishu.ownerCards(); len(cards) != 0 {
				t.Fatalf("a refreshable token sent the owner %d cards", len(cards))
			}
			endOwnerMeeting(t, svc, feishu, ctx)
			logs := host.allLogs()
			if !strings.Contains(logs, fmt.Sprintf("category=token_invalid code=%d", code)) {
				t.Fatalf("the refused token is not logged as token_invalid:\n%s", logs)
			}
			noSecretsLogged(t, logs)
		})
	}
}

// A refused token whose refresh is refused too (revoked, used elsewhere, run out): the owner gets one card in that
// same ask, and none again while the app keeps probing.
func TestRealtimeOwnerRefreshRefusedAsksAtOnce(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	feishu.gone, feishu.goneCode = testUserToken, codeUserTokenExpired
	ext := newRefusingExtension(t)
	capPort := newFakeCapturePort(true)
	svc, host, _, ctx := startOwnerMeetingWith(t, feishu, ext, capPort, capPort.lastFeedOpened,
		&fakeGrant{token: testUserToken}, // its refresh gives nothing: refused
		func(s *Service) { s.SetRealtimeRefusal(-1, 100*time.Millisecond, time.Hour) })
	waitUntil(t, "the owner's card", func() bool { return len(feishu.ownerCards()) == 1 })
	if n := feishu.appCalls.Load(); n != 1 {
		t.Fatalf("app identity asked %d times before the card, want 1: the card came with the first refusal", n)
	}
	waitUntil(t, "a second probe as the app", func() bool { return feishu.appCalls.Load() >= 2 })
	if len(feishu.ownerCards()) != 1 || host.asked() != 1 {
		t.Fatalf("owner cards %d, asks %d after another probe; want 1 and 1", len(feishu.ownerCards()), host.asked())
	}
	endOwnerMeeting(t, svc, feishu, ctx)
	noSecretsLogged(t, host.allLogs())
}

// Rules 2 and 3: without a grant to use (never given, or its refresh refused) the owner gets one card with the
// authorization link; the app's identity goes on probing meanwhile and no second card comes, from this session or a
// second one of the same meeting; once the owner taps, the running meeting asks again at once, as the owner, and the
// audio comes without inviting the bot again.
func TestRealtimeRefusedAsksOwnerOnceAndConnectsAfterTap(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	feishu.asUser = func(_ int, token string) string {
		if token == testUserToken {
			return testUserURL
		}
		return ""
	}
	ext := newRefusingExtension(t)
	capPort := newFakeCapturePort(true)
	// Two quick probes as the app, then a wait far longer than the test: only the owner's tap can bring the audio.
	svc, host, feed, ctx := startOwnerMeeting(t, feishu, ext, capPort, capPort.lastFeedOpened, "",
		func(s *Service) { s.SetRealtimeRefusal(-1, 100*time.Millisecond, 100*time.Millisecond, time.Hour) })

	waitUntil(t, "the owner's card", func() bool { return len(feishu.ownerCards()) == 1 })
	waitUntil(t, "three refused attempts as the app", func() bool { return len(ext.endTimes()) >= 3 })
	cards := feishu.ownerCards()
	if len(cards) != 1 || host.asked() != 1 {
		t.Fatalf("owner cards %d, authorization asks %d; want 1 and 1 across the probes", len(cards), host.asked())
	}
	if cards[0].ReceiveID != "ou_owner" || !strings.Contains(cards[0].Content, testOwnerLink) {
		t.Fatalf("the card does not take the owner to the authorization: %+v", cards[0])
	}
	if n := feishu.appCalls.Load(); n < 3 {
		t.Fatalf("app identity asked %d times before the tap, want it to go on probing", n)
	}
	if got := feed.speakReasons(); !slices.Equal(got, []recordingwire.SpeakUnavailable{recordingwire.SpeakRealtimeRefused}) {
		t.Fatalf("feed reasons before the tap = %v, want realtime_refused (running on captions)", got)
	}
	// A second session of the same meeting (a re-invite) sends no card: it waits for the same authorization.
	second := newSession(svc, feishu.client(), capPort, "123123123", feishu.joinMeetingID, "Weekly Sync")
	second.forOwner("ou_owner", nil)
	second.realtime.setLife(ctx)
	second.askOwnerOnce(second.recordingID)
	if host.asked() != 1 || host.awaited() != 1 || len(feishu.ownerCards()) != 1 {
		t.Fatalf("after a second session: asks %d, awaits %d, cards %d; want 1, 1, 1", host.asked(), host.awaited(), len(feishu.ownerCards()))
	}

	feishu.fakeFeishuServer.mu.Lock()
	joins := len(feishu.joinCalls)
	feishu.fakeFeishuServer.mu.Unlock()
	tapped := time.Now()
	host.tap(testUserToken)
	waitUntil(t, "audio as the owner after the tap", func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return len(feed.audio) > 0 && feed.canSpeak
	})
	if waited := time.Since(tapped); waited > 3*time.Second {
		t.Fatalf("the meeting took %s to ask again after the tap", waited)
	}
	if got := feed.speakReasons(); !slices.Equal(got, []recordingwire.SpeakUnavailable{recordingwire.SpeakRealtimeRefused, ""}) {
		t.Fatalf("feed reasons after the tap = %v, want the refusal cleared", got)
	}
	feishu.fakeFeishuServer.mu.Lock()
	rejoined := len(feishu.joinCalls) != joins
	feishu.fakeFeishuServer.mu.Unlock()
	if rejoined {
		t.Fatal("the bot joined the meeting again to connect")
	}
	if len(feishu.ownerCards()) != 1 {
		t.Fatal("a second card went out")
	}
	endOwnerMeeting(t, svc, feishu, ctx)
	logs := host.allLogs()
	if !strings.Contains(logs, "asked the owner to authorize realtime audio") || !strings.Contains(logs, "identity=user") {
		t.Fatalf("logs do not show the ask and the owner's identity:\n%s", logs)
	}
	noSecretsLogged(t, logs)
}

// askingCapture is the fake capture port that also answers caption questions (the recording module's
// AskFromCaptions) and keeps that the owner was asked (MarkCaptureOwnerAsked, read back by ActiveCaptures).
type askingCapture struct {
	*fakeCapturePort
	mu       sync.Mutex
	asked    []float64
	ids      []string
	noAnswer bool // the conversation finds the caption was not for Persona
	ownerAt  map[string]time.Time
}

func (c *askingCapture) AskFromCaptions(_ context.Context, _ string, askID string, at float64) (recordingwire.LiveAsk, error) {
	c.mu.Lock()
	c.asked = append(c.asked, at)
	c.ids = append(c.ids, askID)
	noAnswer := c.noAnswer
	c.mu.Unlock()
	if noAnswer {
		return recordingwire.LiveAsk{ID: askID, State: "failed", Error: "no_answer", Captions: true}, nil
	}
	return recordingwire.LiveAsk{ID: askID, State: "answered", Answer: "We agreed to ship on Friday.", Captions: true}, nil
}

func (c *askingCapture) MarkCaptureOwnerAsked(_ context.Context, id string, at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ownerAt == nil {
		c.ownerAt = map[string]time.Time{}
	}
	if _, ok := c.ownerAt[id]; !ok {
		c.ownerAt[id] = at
	}
	return nil
}

func (c *askingCapture) ActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	out, err := c.fakeCapturePort.ActiveCaptures(ctx, kind)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range out {
		if at, ok := c.ownerAt[string(out[i].ID)]; ok {
			out[i].Capture.OwnerAskedAt = at
		}
	}
	return out, err
}

func (c *askingCapture) asks() []float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

// Rule 4: neither identity gets the live audio, so the meeting runs on Feishu's captions; a caption that calls
// Persona by name is asked about in the meeting's conversation (a heard question at the caption's end), and the
// answer reaches the owner in Feishu. A caption that only contains the letters ("personal") is not a call.
func TestBothRefusedCaptionsAskTheMeetingConversation(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	feishu.asUser = func(int, string) string { return "" } // the owner is refused too
	joinedAt := time.Now()
	line := func(id, speaker, text string, at time.Duration) map[string]any {
		return map[string]any{
			"speaker":       map[string]any{"user_name": speaker, "id": "ou_" + strings.ToLower(speaker)},
			"text":          text,
			"sentence_id":   id,
			"start_time_ms": fmt.Sprintf("%d", joinedAt.Add(at).UnixMilli()),
			"end_time_ms":   fmt.Sprintf("%d", joinedAt.Add(at+2*time.Second).UnixMilli()),
		}
	}
	var onCaptions, served atomic.Bool
	feishu.eventPageFn = func(int, string) map[string]any {
		events := []any{}
		// Captions once the meeting runs on captions, as they would come while it does.
		if onCaptions.Load() && served.CompareAndSwap(false, true) {
			events = append(events, map[string]any{
				"event_type": "transcript_received",
				"payload": map[string]any{"transcript_received_items": []any{
					line("c1", "Sam", "That is a personal matter, let's move on.", 3*time.Second),
					line("c2", "Sam", "Persona, what did we decide about the launch?", 6*time.Second),
				}},
			})
		}
		return map[string]any{"code": 0, "data": map[string]any{"events": events, "has_more": false}}
	}
	ext := newRefusingExtension(t)
	base := newFakeCapturePort(true)
	capPort := &askingCapture{fakeCapturePort: base}
	svc, host, feed, ctx := startOwnerMeeting(t, feishu, ext, capPort, base.lastFeedOpened, testUserToken,
		func(s *Service) { s.SetRealtimeRefusal(-1, time.Hour) })

	waitUntil(t, "running on captions", func() bool {
		return slices.Contains(feed.speakReasons(), recordingwire.SpeakRealtimeRefused)
	})
	onCaptions.Store(true)
	waitUntil(t, "the addressed caption asked about", func() bool { return len(capPort.asks()) == 1 })
	waitUntil(t, "the answer sent to the owner", func() bool { return len(feishu.textsTo("ou_owner")) == 1 })
	if at := capPort.asks()[0]; at < 7 || at > 9 {
		t.Fatalf("heard question at %.1f s, want the addressed caption's end (about 8 s)", at)
	}
	msg := feishu.textsTo("ou_owner")[0]
	if !strings.Contains(msg, "Persona, what did we decide about the launch?") || !strings.Contains(msg, "We agreed to ship on Friday.") ||
		!strings.Contains(msg, "Sam") {
		t.Fatalf("the owner's message = %q", msg)
	}
	if n := feishu.userCalls.Load(); n == 0 {
		t.Fatal("the owner's identity was never tried")
	}
	if cards := feishu.ownerCards(); len(cards) != 0 {
		t.Fatalf("a granted owner whose identity is refused too got %d authorization cards", len(cards))
	}
	endOwnerMeeting(t, svc, feishu, ctx)
	if n := len(capPort.asks()); n != 1 {
		t.Fatalf("captions asked about = %d, want only the one that called Persona", n)
	}
	logs := host.allLogs()
	if !strings.Contains(logs, "identity=user category=permission_denied code=121005") {
		t.Fatalf("logs do not say the owner's identity was refused too:\n%s", logs)
	}
	noSecretsLogged(t, logs)
}

// A listener meeting on captions takes no questions from them: Persona stays silent as the role says.
func TestCaptionsAskOnlyAsParticipant(t *testing.T) {
	svc := NewService(&fakeHost{t: t, enabled: true})
	capPort := &askingCapture{fakeCapturePort: newFakeCapturePort(true)}
	sess := newSession(svc, nil, capPort, "123123123", "m_listen", "Weekly Sync")
	sess.clock = newCaptionClock(time.Now())
	sess.attendance = recordingwire.AttendanceListener
	sess.setSpeakUnavailable(recordingwire.SpeakRealtimeRefused)
	sess.heard.names = []string{defaultPersonaName} // no client to read the bot's name from: the guard is what is tested
	sess.captions = append(sess.captions, captionEntry{sentenceID: "c1", speaker: "Sam", text: "Persona, are you there?", seenAt: time.Now()})
	sess.askAddressedCaptions(t.Context())
	if err := svc.Wait(t.Context()); err != nil { // any question it started has been asked
		t.Fatal(err)
	}
	if n := len(capPort.asks()); n != 0 {
		t.Fatalf("a listener asked %d questions from captions", n)
	}
	if sess.heard.checked != 1 {
		t.Fatalf("captions looked at = %d, want 1 (marked, so a later turn to participant never answers them)", sess.heard.checked)
	}
	// The same caption as a participant is asked about: the role is what kept it quiet.
	sess.attendance = recordingwire.AttendanceParticipant
	sess.heard.checked = 0
	sess.askAddressedCaptions(t.Context())
	waitUntil(t, "the participant's caption question", func() bool { return len(capPort.asks()) == 1 })
	if err := svc.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// What calls on Persona, and what only mentions it or contains the letters.
func TestAddressesPersona(t *testing.T) {
	names := []string{"Persona", "小助手"}
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"Persona, what's next?", true},
		{"hey persona can you check", true},
		{"OK so Persona what did we decide", true},
		{"PERSONA?", true},
		{"Persona", true},
		{"那 Persona 你怎么看", true},
		{"Persona你怎么看", true},
		{"小助手，帮我记一下", true},
		{"What did we decide, Persona?", true},
		{"上次定的是什么，Persona？", true},
		// mentions, not calls
		{"We should upgrade Persona next week", false},
		{"I'll ask Persona privately later", false},
		{"Let's ask Persona", false},
		{"Persona is our meeting assistant", false},
		{"Persona's notes were good", false},
		{"那个 Persona 挺好用的", false},
		{"Can you ask Persona?", false},
		// the letters only
		{"That's a personal matter", false},
		{"personas and markets", false},
		{"Personally, I disagree", false},
		{"no name here", false},
	} {
		if got := addressesPersona(tc.text, names); got != tc.want {
			t.Errorf("addressesPersona(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
	if id := captionAskID("rec", "s1"); id != captionAskID("rec", "s1") || len(id) != 36 || id[14] != '4' {
		t.Fatalf("caption ask id %q is not a stable UUID", id)
	}
}

// Rule 4's filter: on captions, a mention of Persona is not asked about at all, and a call the meeting's conversation
// finds was not for Persona (a question for the owner, say) ends without an answer: the owner hears nothing of either.
func TestCaptionsMentionsAndOwnerQuestionsTellNobody(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	feishu.asUser = func(int, string) string { return "" }
	joinedAt := time.Now()
	line := func(id, text string, at time.Duration) map[string]any {
		return map[string]any{
			"speaker": map[string]any{"user_name": "Sam", "id": "ou_sam"}, "text": text, "sentence_id": id,
			"start_time_ms": fmt.Sprintf("%d", joinedAt.Add(at).UnixMilli()),
			"end_time_ms":   fmt.Sprintf("%d", joinedAt.Add(at+2*time.Second).UnixMilli()),
		}
	}
	var onCaptions, served atomic.Bool
	feishu.eventPageFn = func(int, string) map[string]any {
		events := []any{}
		if onCaptions.Load() && served.CompareAndSwap(false, true) {
			events = append(events, map[string]any{"event_type": "transcript_received", "payload": map[string]any{
				"transcript_received_items": []any{
					line("m1", "We should upgrade Persona next week.", 3*time.Second),
					line("m2", "I'll ask Persona privately later.", 5*time.Second),
					line("q1", "Persona, Alex, can you send me the deck?", 8*time.Second), // for the owner, not Persona
				},
			}})
		}
		return map[string]any{"code": 0, "data": map[string]any{"events": events, "has_more": false}}
	}
	ext := newRefusingExtension(t)
	base := newFakeCapturePort(true)
	capPort := &askingCapture{fakeCapturePort: base, noAnswer: true}
	svc, host, feed, ctx := startOwnerMeeting(t, feishu, ext, capPort, base.lastFeedOpened, testUserToken,
		func(s *Service) { s.SetRealtimeRefusal(-1, time.Hour) })
	waitUntil(t, "running on captions", func() bool {
		return slices.Contains(feed.speakReasons(), recordingwire.SpeakRealtimeRefused)
	})
	onCaptions.Store(true)
	waitUntil(t, "the call asked about", func() bool { return len(capPort.asks()) == 1 })
	endOwnerMeeting(t, svc, feishu, ctx)
	if n := len(capPort.asks()); n != 1 {
		t.Fatalf("captions asked about = %d, want only the call (no mention)", n)
	}
	if msgs := feishu.textsTo("ou_owner"); len(msgs) != 0 {
		t.Fatalf("the owner was told %q about a caption that was not for Persona", msgs)
	}
	if logs := host.allLogs(); !strings.Contains(logs, "a caption question got no answer") {
		t.Fatalf("no trace of the unanswered question:\n%s", logs)
	}
}

// N1: nothing goes to the owner within the join grace (a refusal then may be the join race): the card comes only once
// the grace is over, however often the extension asked meanwhile.
func TestRealtimeOwnerAskWaitsForTheJoinGrace(t *testing.T) {
	feishu := newIdentityFeishu(t)
	var first atomic.Int64
	feishu.asApp = func(int) string {
		first.CompareAndSwap(0, time.Now().UnixNano())
		return ""
	}
	ext := newRefusingExtension(t)
	capPort := newFakeCapturePort(true)
	const grace = time.Second
	g := &fakeGrant{}
	svc, host, _, ctx := startOwnerMeetingWith(t, feishu, ext, capPort, capPort.lastFeedOpened, g,
		func(s *Service) { s.SetRealtimeRefusal(grace, time.Hour) })
	waitUntil(t, "the owner's card", func() bool { return len(feishu.ownerCards()) == 1 })
	g.mu.Lock()
	askedAt := g.askedAt
	g.mu.Unlock()
	if n := feishu.appCalls.Load(); n < 3 {
		t.Fatalf("app identity asked %d times, want the extension's asks within the grace answered as before", n)
	}
	if waited := askedAt.Sub(time.Unix(0, first.Load())); waited < grace-200*time.Millisecond {
		t.Fatalf("the owner was asked %s after the first refusal, within the %s join grace", waited, grace)
	}
	endOwnerMeeting(t, svc, feishu, ctx)
	if host.asked() != 1 {
		t.Fatalf("asks = %d, want 1", host.asked())
	}
}

// N1: a device flow Feishu does not offer sends no card; the meeting goes on as the app, probing as before.
func TestRealtimeOwnerDeviceFlowNotOffered(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	ext := newRefusingExtension(t)
	capPort := newFakeCapturePort(true)
	svc, host, _, ctx := startOwnerMeetingWith(t, feishu, ext, capPort, capPort.lastFeedOpened,
		&fakeGrant{askErr: &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Op: "device", Msg: "not offered"}},
		func(s *Service) { s.SetRealtimeRefusal(-1, 100*time.Millisecond) })
	waitUntil(t, "probes as the app", func() bool { return feishu.appCalls.Load() >= 3 })
	endOwnerMeeting(t, svc, feishu, ctx)
	logs := host.allLogs()
	if cards := feishu.ownerCards(); len(cards) != 0 || host.asked() != 1 {
		t.Fatalf("cards %d, asks %d; want none and one", len(cards), host.asked())
	}
	if !strings.Contains(logs, "cannot ask the owner to authorize") || !strings.Contains(logs, "going on as the app") {
		t.Fatalf("logs do not say the owner could not be asked:\n%s", logs)
	}
}

// B3: the waiting ends with the meeting. A meeting that ends while its ask is still under way (a slow device flow)
// sends no card, and the context its wait was registered with ends with it, so the authorization stops being polled
// for it (larksync's AskOwner drops the waiter; TestAskOwnerStopsWithTheLastMeeting).
func TestRealtimeOwnerAskEndsWithTheMeeting(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	ext := newRefusingExtension(t)
	capPort := newFakeCapturePort(true)
	g := &fakeGrant{block: true}
	svc, host, _, ctx := startOwnerMeetingWith(t, feishu, ext, capPort, capPort.lastFeedOpened, g,
		func(s *Service) { s.SetRealtimeRefusal(-1, time.Hour) })
	waitUntil(t, "the ask under way", func() bool { return host.asked() == 1 })
	endOwnerMeeting(t, svc, feishu, ctx)
	if cards := feishu.ownerCards(); len(cards) != 0 {
		t.Fatalf("an ended meeting sent %d cards", len(cards))
	}
	g.mu.Lock()
	askCtx := g.askCtxs[0]
	g.mu.Unlock()
	if askCtx.Err() == nil {
		t.Fatal("the wait for the owner outlived the meeting")
	}
	host.tap(testUserToken) // a tap after the meeting wakes nothing
	if logs := host.allLogs(); strings.Contains(logs, "asking again") {
		t.Fatalf("an ended meeting was woken:\n%s", logs)
	}
}

// B2: one card a meeting, also across a restart. The first hub sends the card and keeps that it did in the capture;
// the restarted hub recovers the meeting, sends no second card and starts no second authorization, but waits for the
// one already sent; the owner's tap on that card connects the recovered meeting.
func TestRealtimeOwnerAskSurvivesARestart(t *testing.T) {
	feishu := newIdentityFeishu(t)
	feishu.asApp = func(int) string { return "" }
	feishu.asUser = func(_ int, token string) string {
		if token == testUserToken {
			return testUserURL
		}
		return ""
	}
	ext := newRefusingExtension(t)
	base := newFakeCapturePort(true)
	capPort := &askingCapture{fakeCapturePort: base}
	g := &fakeGrant{}
	tune := func(s *Service) {
		s.SetIntervals(20*time.Millisecond, 50*time.Millisecond)
		s.SetAudioRetryDelay(20 * time.Millisecond)
		s.SetRealtimeRefusal(-1, time.Hour)
	}
	newHub := func(ctx context.Context) (*Service, *ownerHost) {
		host := &ownerHost{fakeHost: &fakeHost{
			t: t, runCtx: ctx, client: feishu.client(), ownerOpenID: "ou_owner", botOpenID: "ou_bot_self",
			enabled: true, cap: capPort, dialAudio: ext.dial, prefAtt: recordingwire.AttendanceParticipant,
		}, g: g}
		svc := NewService(host)
		tune(svc)
		svc.Start(ctx)
		return svc, host
	}

	ctxA, stopA := context.WithCancel(t.Context())
	svcA, hostA := newHub(ctxA)
	svcA.OnInvite(ctxA, larkmeetingwire.Invite{EventID: "evt_restart", MeetingNo: "123123123", CallID: "call_restart",
		Topic: "Weekly Sync", InviterOpenID: "ou_owner", InviterName: "Alex"})
	<-base.lastFeedOpened
	waitUntil(t, "the first hub's card", func() bool { return len(feishu.ownerCards()) == 1 })
	capPort.mu.Lock()
	marked := len(capPort.ownerAt)
	capPort.mu.Unlock()
	if marked != 1 {
		t.Fatalf("captures marked as asked = %d, want 1", marked)
	}
	stopA() // the hub restarts; the meeting goes on
	if err := svcA.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

	ctxB, stopB := context.WithCancel(t.Context())
	defer stopB()
	svcB, hostB := newHub(ctxB)
	feedB := <-base.lastFeedOpened
	waitUntil(t, "the recovered meeting waits for the same authorization", func() bool { return hostB.awaited() == 1 })
	if hostB.asked() != 1 || len(feishu.ownerCards()) != 1 {
		t.Fatalf("after the restart: asks %d, cards %d; want 1 and 1 (no second device flow, no second card)", hostB.asked(), len(feishu.ownerCards()))
	}
	hostB.tap(testUserToken) // the owner taps the card the first hub sent
	waitUntil(t, "the recovered meeting connects as the owner", func() bool {
		feedB.mu.Lock()
		defer feedB.mu.Unlock()
		return len(feedB.audio) > 0
	})
	svcB.OnEnded(ctxB, larkmeetingwire.Ended{MeetingID: larkmeetingwire.MeetingID(feishu.joinMeetingID)})
	if err := svcB.Wait(ctxB); err != nil {
		t.Fatal(err)
	}
	noSecretsLogged(t, hostA.allLogs()+"\n"+hostB.allLogs())
}
