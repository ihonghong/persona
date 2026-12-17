package extmgr

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/meetings"
	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// While Feishu lets the bot in, and while its session is launched, with the real meeting service on Postgres: a join
// being let in holds the assistant, a switch of the joining meanwhile records, posts and says nothing, and a pick
// made while the kept joins are first read waits for that read.

// secondProvider is a provider beside Feishu whose joins get into their meeting at once.
type secondProvider struct {
	mu    sync.Mutex
	joins []meetingwire.JoinOrder
}

func (p *secondProvider) ID() meetingwire.MeetingProviderID { return "other" }
func (p *secondProvider) Binding() meetingwire.Binding {
	return meetingwire.Binding{State: meetingwire.BindingReady, Account: "other-account", Gen: 1}
}
func (p *secondProvider) Calendar(context.Context, string, time.Time, time.Time) (meetingwire.CalendarRead, error) {
	return meetingwire.CalendarRead{Access: meetingwire.MeetingCalendarAccessReady}, nil
}
func (p *secondProvider) Event(context.Context, string, meetingwire.MeetingEventID) (meetingwire.Occurrence, meetingwire.EventState, error) {
	return meetingwire.Occurrence{}, meetingwire.EventGone, nil
}
func (p *secondProvider) Series(context.Context, string, meetingwire.MeetingSeriesID, time.Time, time.Time) ([]meetingwire.Occurrence, error) {
	return nil, nil
}
func (p *secondProvider) AskCalendarGrant(context.Context) (string, error) { return "", nil }
func (p *secondProvider) ParseMeeting(input string) (string, string, bool) {
	s := strings.TrimSpace(input)
	return s, s, s != ""
}
func (p *secondProvider) CheckPasscode(string) error { return nil }
func (p *secondProvider) Join(_ context.Context, o meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.joins = append(p.joins, o)
	return meetingwire.MeetingJoin{Provider: "other", JoinID: o.JoinID, State: meetingwire.MeetingJoinStateJoined}, nil
}
func (p *secondProvider) JoinStatus(context.Context, meetingwire.MeetingJoinID) (meetingwire.MeetingJoin, bool) {
	return meetingwire.MeetingJoin{}, false
}
func (p *secondProvider) StopJoin(context.Context, meetingwire.MeetingJoinID) bool { return false }
func (p *secondProvider) Holds(context.Context, meetingwire.MeetingJoinID) meetingwire.HoldState {
	return meetingwire.HoldInMeeting
}
func (p *secondProvider) TellOwner(context.Context, string, string, string) error { return nil }

func (p *secondProvider) joined() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.joins)
}

// withSecond is the manager's meetings host with a second provider beside the build's.
type withSecond struct {
	meetingsHost
	second meetingwire.Provider
}

func (a withSecond) Providers() []meetingwire.Provider {
	return append(a.meetingsHost.Providers(), a.second)
}

// joinFeishuAsked starts Feishu's join of order through ask and answers once Feishu is asked to let the bot in, with a
// func that lets it in and answers what the join answered.
func joinFeishuAsked(t *testing.T, world *joinE2EWorld, ask func() (meetingwire.MeetingJoin, error)) func() (meetingwire.MeetingJoin, error) {
	t.Helper()
	world.meetings.start("123456789")
	gate, asked := make(chan struct{}), make(chan struct{})
	world.meetings.mu.Lock()
	world.meetings.gate, world.meetings.asked = gate, asked
	world.meetings.mu.Unlock()
	type answer struct {
		j   meetingwire.MeetingJoin
		err error
	}
	done := make(chan answer, 1)
	go func() {
		j, err := ask()
		done <- answer{j, err}
	}()
	<-asked
	return func() (meetingwire.MeetingJoin, error) {
		close(gate)
		a := <-done
		return a.j, a.err
	}
}

// A join Feishu is still asked to let the bot into holds the assistant: the provider says it waits (it is not let go
// for none), and the meetings layer tells a join now at another provider that the assistant is busy; never two
// meetings at once.
func TestAJoinFeishuIsLettingInHoldsTheAssistant(t *testing.T) {
	t.Run("the provider says it waits", func(t *testing.T) {
		world := newJoinE2EWorld(t)
		hub := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
		p := hub.w.h.larkMeeting().MeetingProvider()
		bd := p.Binding()
		const id = meetingwire.MeetingJoinID("44444444-4444-4444-8444-444444444444")
		finish := joinFeishuAsked(t, world, func() (meetingwire.MeetingJoin, error) {
			return p.Join(t.Context(), meetingwire.JoinOrder{Account: bd.Account, Gen: bd.Gen, JoinID: id, Meeting: "123456789",
				Title: "Sync", Background: true})
		})
		held := p.Holds(t.Context(), id)
		if j, err := finish(); err != nil || j.State != meetingwire.MeetingJoinStateJoined {
			t.Fatalf("the join: %+v %v", j, err)
		}
		if held != meetingwire.HoldWaiting {
			t.Fatalf("while Feishu lets the bot in, the provider says %q of its join", held)
		}
		if got := p.Holds(t.Context(), id); got != meetingwire.HoldInMeeting {
			t.Fatalf("once in, the provider says %q of its join", got)
		}
	})
	t.Run("a join now elsewhere is busy", func(t *testing.T) {
		world := newJoinE2EWorld(t)
		hub := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
		other := &secondProvider{}
		svc := meetings.New(withSecond{meetingsHost: meetingsHost{hub.w.h}, second: other})
		finish := joinFeishuAsked(t, world, func() (meetingwire.MeetingJoin, error) {
			return svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "feishu", Input: "123456789"})
		})
		second, err := svc.Join(t.Context(), meetingwire.MeetingJoinRequest{Provider: "other", Input: "999999999"})
		first, ferr := finish()
		if err != nil || ferr != nil || first.State != meetingwire.MeetingJoinStateJoined {
			t.Fatalf("the joins: %+v %v; %+v %v", first, ferr, second, err)
		}
		if second.State != meetingwire.MeetingJoinStateFailed || second.Reason != "busy" || other.joined() != 0 {
			t.Fatalf("a join now went ahead while Feishu was letting the bot into another meeting: %+v", second)
		}
	})
}

// pausedLayer is the recording layer whose capture's first write of a recording waits, once begun, until released.
type pausedLayer struct {
	recordinghost.Layer
	once            sync.Once
	reached, goOn   chan struct{}
	pauseRecordings atomic.Bool
}

func (l *pausedLayer) Capture() recordinghost.Capture {
	return pausedCapture{Capture: l.Layer.Capture(), l: l}
}

type pausedCapture struct {
	recordinghost.Capture
	l *pausedLayer
}

func (c pausedCapture) Put(ctx context.Context, id string, u recordingwire.RecordingUpload) (recordingwire.RecordingPut, error) {
	if c.l.pauseRecordings.Load() {
		c.l.once.Do(func() {
			close(c.l.reached)
			<-c.l.goOn
		})
	}
	return c.Capture.Put(ctx, id, u)
}

// Joining switched off and on again while the bot's session is launched (Feishu let it in, its pick was still current
// then): nothing of that meeting is recorded, posted to the owner or said in the meeting, the bot leaves, and the
// join answers that it was revoked. Asked right before each, whatever the calls before it took.
func TestARevocationWhileTheSessionLaunchesPostsNothing(t *testing.T) {
	for _, at := range []string{"while the meeting is read", "while its recording begins"} {
		t.Run(at, func(t *testing.T) {
			world := newJoinE2EWorld(t)
			layer := &pausedLayer{Layer: world.layer, reached: make(chan struct{}), goOn: make(chan struct{})}
			hub := newJoinE2EHub(t, world.database, world.dir, world.api, layer, true)
			p := hub.w.h.larkMeeting().MeetingProvider()
			bd := p.Binding()
			before, leaves := len(sentToOwner(world.api)), callsTo(world.api, "POST /open-apis/vc/v1/bots/leave")
			world.meetings.start("123456789")
			reached, goOn := layer.reached, layer.goOn
			if at == "while the meeting is read" {
				reached, goOn = make(chan struct{}), make(chan struct{})
				var once sync.Once
				world.api.mu.Lock()
				extra := world.api.extra
				world.api.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
					if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/") &&
						!strings.HasSuffix(r.URL.Path, "/events") {
						once.Do(func() {
							close(reached)
							<-goOn
						})
					}
					return extra(w, r, body)
				}
				world.api.mu.Unlock()
			} else {
				layer.pauseRecordings.Store(true)
			}
			done := make(chan error, 1)
			go func() {
				_, err := p.Join(t.Context(), meetingwire.JoinOrder{Account: bd.Account, Gen: bd.Gen,
					JoinID: "33333333-3333-4333-8333-333333333333", Meeting: "123456789", Title: "Board", Background: true})
				done <- err
			}()
			<-reached
			switchJoining(t, hub.w, false)
			switchJoining(t, hub.w, true)
			close(goOn)
			if err := <-done; !errors.Is(err, meetingwire.ErrAccountChanged) {
				t.Fatalf("the join answered %v, not that it was revoked", err)
			}
			eventually(t, 5*time.Second, "the bot left", func() bool {
				return callsTo(world.api, "POST /open-apis/vc/v1/bots/leave") > leaves
			})
			world.meetings.mu.Lock()
			said := world.meetings.messages
			world.meetings.mu.Unlock()
			if sent := sentToOwner(world.api)[before:]; len(sent) != 0 || said != 0 {
				t.Fatalf("a revoked join posted %d messages to the owner and said %d in the meeting: %q", len(sent), said, sent)
			}
			actives, err := world.layer.Capture().ActiveCaptures(t.Context(), recordingwire.CaptureKindLark)
			if err != nil {
				t.Fatal(err)
			}
			if len(actives) != 0 {
				t.Fatalf("a revoked join left a recording going: %+v", actives)
			}
		})
	}
}

// callsTo counts the calls the fake platform got that begin with prefix.
func callsTo(api *fakeOpenAPI, prefix string) int {
	api.mu.Lock()
	defer api.mu.Unlock()
	n := 0
	for _, c := range api.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// joinsReadOnceFails is the manager's store whose next read of the kept joins fails once it went on.
type joinsReadOnceFails struct {
	*flakyJoinsStore
	failOnce atomic.Bool
}

func (s *joinsReadOnceFails) Setting(ctx context.Context, key string, out any) (bool, error) {
	found, err := s.flakyJoinsStore.Setting(ctx, key, out)
	if key == larkmeetingwire.SettingMeetingJoins && s.failOnce.CompareAndSwap(true, false) {
		return false, errors.New("the kept joins cannot be read now")
	}
	return found, err
}

// A pick made while the start still reads the kept joins (and that read fails) waits for it, and has them read again:
// what it keeps is kept beside the waits from before, never over them. (Without the wait it would go to Feishu with
// the read held, and keep its wait over the one before.) The wait from before was kept by a version that kept no hold
// for it in the meetings layer, so the pick is not told the assistant is busy.
func TestAPickDuringTheFirstReadOfTheKeptJoinsWaitsForIt(t *testing.T) {
	world := newJoinE2EWorld(t)
	first := newJoinE2EHub(t, world.database, world.dir, world.api, world.layer, true)
	if out, err := first.w.h.larkMeeting().JoinByNumber(t.Context(), larkmeetingwire.LarkMeetingJoinRequest{MeetingNo: "111 111 111"}); err != nil ||
		out.State != larkmeetingwire.LarkMeetingJoinStateWaiting {
		t.Fatalf("the first wait: %+v %v", out, err)
	}
	first.stop()

	store := &joinsReadOnceFails{flakyJoinsStore: &flakyJoinsStore{DB: world.database, joinsRead: make(chan struct{}),
		joinsGo: make(chan struct{})}}
	store.failOnce.Store(true)
	reached, readGo := store.joinsRead, store.joinsGo
	h := newTestManager(t)
	h.cfg.dir, h.opts.Dir = world.dir, world.dir
	h.secret = secretkey.NewWithFallback(filepath.Join(world.dir, "secret.key"))
	h.store = store
	h.opts.RecordingCapture = world.layer.Capture
	a := withAssistant(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	mux := http.NewServeMux()
	h.botRoutes(mux)
	w := &botWorld{h: h, st: newBotStore(), api: world.api, a: a, mux: mux, ctx: ctx}
	w.botStarted(t)
	routes := http.NewServeMux()
	h.larkMeetingJoinRoutes(routes)
	second := &joinE2EHub{w: w, stop: cancel, routes: routes}
	started := make(chan struct{})
	go func() {
		defer close(started)
		h.larkMeetingStart(ctx)
	}()
	<-reached // the start reads the kept joins

	gate, asked := make(chan struct{}), make(chan struct{})
	world.meetings.mu.Lock()
	world.meetings.gate, world.meetings.asked = gate, asked
	world.meetings.mu.Unlock()
	type answer struct {
		code int
		out  map[string]any
	}
	picked := make(chan answer, 1)
	go func() {
		code, out := second.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"222 222 222"}`)
		picked <- answer{code, out}
	}()
	wentOn := false
	eventually(t, 10*time.Second, "the pick waits for the read, or goes to Feishu without it", func() bool {
		select {
		case <-asked:
			wentOn = true
			return true
		default:
			return pickWaitsForTheRead()
		}
	})
	if wentOn {
		close(gate) // it took the joins for read before they were: its answer comes first, then the read fails
		got := <-picked
		close(readGo)
		<-started
		t.Fatalf("the pick went to Feishu while the kept joins were still read (answered %d %v); kept now: %v",
			got.code, got.out, keptJoinsRaw(t, world.database))
	}
	close(readGo) // the start's read fails; the pick reads them itself
	<-asked
	close(gate)
	got := <-picked
	<-started
	if got.code != http.StatusOK || got.out["state"] != "waiting" {
		t.Fatalf("the pick: %d %v", got.code, got.out)
	}
	numbers := map[any]bool{}
	for _, k := range keptJoinsRaw(t, world.database) {
		numbers[k["meeting_no"]] = true
	}
	if !numbers["111111111"] || !numbers["222222222"] {
		t.Fatalf("the waits kept after a pick during the first read: %v", numbers)
	}
}

// pickWaitsForTheRead reports whether a pick waits for the kept joins' read, as the goroutines' stacks say (a lock is
// not a point a test can be told it reached): JoinByNumber on the lock of the read (loadWaiting), or the route for the
// start to restore what it kept (WaitRestored).
func pickWaitsForTheRead() bool {
	buf := make([]byte, 8<<20)
	n := runtime.Stack(buf, true)
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if strings.Contains(g, "[sync.Mutex.Lock") && strings.Contains(g, ").loadWaiting(") && strings.Contains(g, ").JoinByNumber(") {
			return true
		}
		if strings.Contains(g, ").WaitRestored(") && strings.Contains(g, ").joinLarkMeeting(") {
			return true // the route waits for the start to restore what it kept, the read included
		}
	}
	return false
}
